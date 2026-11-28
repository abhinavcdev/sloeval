// Package grafana renders IR into Grafana dashboards (classic JSON model,
// schemaVersion 39). See docs/design/0003-grafana.md.
package grafana

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// SchemaVersion is the pinned Grafana dashboard JSON model version.
const SchemaVersion = 39

// Dashboard is the subset of the Grafana dashboard model sloe emits.
type Dashboard struct {
	UID           string      `json:"uid"`
	Title         string      `json:"title"`
	Description   string      `json:"description,omitempty"`
	Tags          []string    `json:"tags"`
	Timezone      string      `json:"timezone"`
	SchemaVersion int         `json:"schemaVersion"`
	Editable      bool        `json:"editable"`
	GraphTooltip  int         `json:"graphTooltip"`
	Time          TimeRange   `json:"time"`
	Refresh       string      `json:"refresh"`
	Templating    Templating  `json:"templating"`
	Annotations   Annotations `json:"annotations"`
	Links         []Link      `json:"links"`
	Panels        []Panel     `json:"panels"`
}

// TimeRange is the default time range.
type TimeRange struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// Templating holds dashboard variables.
type Templating struct {
	List []Variable `json:"list"`
}

// Annotations holds annotation queries (none are generated).
type Annotations struct {
	List []any `json:"list"`
}

// Link is a dashboard link.
type Link struct {
	Title       string   `json:"title"`
	Type        string   `json:"type"`
	Tags        []string `json:"tags"`
	AsDropdown  bool     `json:"asDropdown"`
	IncludeVars bool     `json:"includeVars"`
	KeepTime    bool     `json:"keepTime"`
}

// Variable is a templating variable.
type Variable struct {
	Name       string         `json:"name"`
	Label      string         `json:"label,omitempty"`
	Type       string         `json:"type"`
	Query      any            `json:"query"`
	Datasource *Datasource    `json:"datasource,omitempty"`
	Refresh    int            `json:"refresh,omitempty"`
	IncludeAll bool           `json:"includeAll,omitempty"`
	AllValue   string         `json:"allValue,omitempty"`
	Multi      bool           `json:"multi,omitempty"`
	Sort       int            `json:"sort,omitempty"`
	Current    map[string]any `json:"current,omitempty"`
}

// Datasource is a datasource reference.
type Datasource struct {
	Type string `json:"type"`
	UID  string `json:"uid"`
}

// promDS references the datasource variable; no concrete datasource is named.
var promDS = &Datasource{Type: "prometheus", UID: "${datasource}"}

// GridPos is a panel position on the 24-column grid.
type GridPos struct {
	H int `json:"h"`
	W int `json:"w"`
	X int `json:"x"`
	Y int `json:"y"`
}

// Panel is a dashboard panel (rows are panels of type "row").
type Panel struct {
	ID              int              `json:"id"`
	Type            string           `json:"type"`
	Title           string           `json:"title"`
	Description     string           `json:"description,omitempty"`
	GridPos         GridPos          `json:"gridPos"`
	Datasource      *Datasource      `json:"datasource,omitempty"`
	Targets         []Target         `json:"targets,omitempty"`
	FieldConfig     *FieldConfig     `json:"fieldConfig,omitempty"`
	Options         map[string]any   `json:"options,omitempty"`
	Transformations []Transformation `json:"transformations,omitempty"`
	Collapsed       *bool            `json:"collapsed,omitempty"`
	Panels          []Panel          `json:"panels,omitempty"`
}

// Target is a Prometheus query.
type Target struct {
	RefID        string      `json:"refId"`
	Datasource   *Datasource `json:"datasource"`
	Expr         string      `json:"expr"`
	LegendFormat string      `json:"legendFormat,omitempty"`
	Instant      bool        `json:"instant,omitempty"`
	Range        bool        `json:"range,omitempty"`
	Format       string      `json:"format,omitempty"`
}

// FieldConfig configures panel fields.
type FieldConfig struct {
	Defaults  FieldDefaults `json:"defaults"`
	Overrides []any         `json:"overrides"`
}

// FieldDefaults are the default field settings.
type FieldDefaults struct {
	Unit       string         `json:"unit,omitempty"`
	Decimals   *int           `json:"decimals,omitempty"`
	Min        *float64       `json:"min,omitempty"`
	Max        *float64       `json:"max,omitempty"`
	Color      map[string]any `json:"color,omitempty"`
	Thresholds *Thresholds    `json:"thresholds,omitempty"`
	Custom     map[string]any `json:"custom,omitempty"`
}

// Thresholds are absolute threshold steps.
type Thresholds struct {
	Mode  string `json:"mode"`
	Steps []Step `json:"steps"`
}

// Step is one threshold step. A nil Value is the base step.
type Step struct {
	Color string   `json:"color"`
	Value *float64 `json:"value"`
}

// Transformation is a Grafana data transformation.
type Transformation struct {
	ID      string         `json:"id"`
	Options map[string]any `json:"options"`
}

// UID returns a stable dashboard UID for a key, within Grafana's 40-char limit.
func UID(key string) string {
	sum := sha256.Sum256([]byte(key))
	return "sloe-" + hex.EncodeToString(sum[:8])
}

func f(v float64) *float64 { return &v }
func i(v int) *int         { return &v }

// Marshal renders a dashboard as indented JSON with a trailing newline.
func Marshal(d Dashboard) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(d); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// layout places panels left to right on the 24-column grid, wrapping rows.
type layout struct {
	x, y, rowH int
	nextID     int
	panels     []Panel
}

func (l *layout) id() int { l.nextID++; return l.nextID }

// row starts a new full-width row panel.
func (l *layout) row(title, description string) {
	l.newline()
	l.panels = append(l.panels, Panel{
		ID: l.id(), Type: "row", Title: title, Description: description,
		GridPos: GridPos{H: 1, W: 24, X: 0, Y: l.y}, Collapsed: new(bool),
	})
	l.y++
}

func (l *layout) newline() {
	if l.x > 0 {
		l.y += l.rowH
		l.x, l.rowH = 0, 0
	}
}

// add places p with width w and height h.
func (l *layout) add(p Panel, w, h int) {
	if l.x+w > 24 {
		l.newline()
	}
	p.ID = l.id()
	p.GridPos = GridPos{H: h, W: w, X: l.x, Y: l.y}
	if p.Type != "row" && p.Type != "text" {
		p.Datasource = promDS
	}
	for t := range p.Targets {
		p.Targets[t].Datasource = promDS
		if p.Targets[t].RefID == "" {
			p.Targets[t].RefID = string(rune('A' + t))
		}
	}
	l.panels = append(l.panels, p)
	l.x += w
	l.rowH = max(l.rowH, h)
}
