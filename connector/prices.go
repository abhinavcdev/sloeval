package sloeconnector

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// PriceTable maps provider and model to token prices.
type PriceTable struct {
	Currency string       `yaml:"currency"`
	Prices   []PriceEntry `yaml:"prices"`
}

// PriceEntry is the price of one model from a date on.
type PriceEntry struct {
	Provider      string `yaml:"provider"`
	Model         string `yaml:"model"`
	Match         string `yaml:"match"` // exact (default) | prefix
	EffectiveFrom string `yaml:"effective_from"`
	PerMillion    Prices `yaml:"per_million_tokens"`

	from time.Time
}

// Prices are USD per 1M tokens. Cache prices default to Input.
type Prices struct {
	Input           float64  `yaml:"input"`
	Output          float64  `yaml:"output"`
	CacheReadInput  *float64 `yaml:"cache_read_input"`
	CacheWriteInput *float64 `yaml:"cache_write_input"`
}

// LoadPriceTable reads and validates a price table file.
func LoadPriceTable(path string) (*PriceTable, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParsePriceTable(b)
}

// ParsePriceTable parses and validates a price table.
func ParsePriceTable(b []byte) (*PriceTable, error) {
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	var t PriceTable
	if err := dec.Decode(&t); err != nil {
		return nil, fmt.Errorf("price table: %w", err)
	}
	if t.Currency != "USD" {
		return nil, fmt.Errorf("price table: currency must be USD, got %q", t.Currency)
	}
	var errs []error
	seen := map[string]int{}
	for i := range t.Prices {
		e := &t.Prices[i]
		at := fmt.Sprintf("price table: prices[%d] (%s/%s)", i, e.Provider, e.Model)
		if e.Provider == "" || e.Model == "" {
			errs = append(errs, fmt.Errorf("%s: provider and model are required", at))
		}
		switch e.Match {
		case "":
			e.Match = "exact"
		case "exact", "prefix":
		default:
			errs = append(errs, fmt.Errorf("%s: match must be exact or prefix", at))
		}
		from, err := time.Parse(time.DateOnly, e.EffectiveFrom)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: effective_from must be a date like 2025-01-31", at))
		}
		e.from = from
		p := e.PerMillion
		for _, v := range []*float64{&p.Input, &p.Output, p.CacheReadInput, p.CacheWriteInput} {
			if v != nil && *v < 0 {
				errs = append(errs, fmt.Errorf("%s: prices must not be negative", at))
				break
			}
		}
		key := strings.Join([]string{e.Provider, e.Model, e.Match, e.EffectiveFrom}, "\x00")
		if j, dup := seen[key]; dup {
			errs = append(errs, fmt.Errorf("%s: duplicates prices[%d]", at, j))
		}
		seen[key] = i
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return &t, nil
}

// Lookup returns the price for provider and model at time t: an exact match
// beats the longest prefix match; among those, the latest effective_from
// not after t wins.
func (t *PriceTable) Lookup(provider, model string, at time.Time) (Prices, bool) {
	var best *PriceEntry
	score := func(e *PriceEntry) (int, time.Time) {
		if e.Match == "exact" {
			return 1 << 30, e.from
		}
		return len(e.Model), e.from
	}
	for i := range t.Prices {
		e := &t.Prices[i]
		if e.Provider != provider || e.from.After(at) {
			continue
		}
		if e.Match == "exact" && e.Model != model || e.Match == "prefix" && !strings.HasPrefix(model, e.Model) {
			continue
		}
		if best == nil {
			best = e
			continue
		}
		s, f := score(e)
		bs, bf := score(best)
		if s > bs || s == bs && f.After(bf) {
			best = e
		}
	}
	if best == nil {
		return Prices{}, false
	}
	return best.PerMillion, true
}

// Tokens are the token counts of one inference call (semconv v0.1.0:
// Input includes cached tokens; Output includes reasoning tokens).
type Tokens struct {
	Input, Output, CacheRead, CacheWrite int64
}

// Cost returns the USD cost of the tokens.
func (p Prices) Cost(t Tokens) float64 {
	cr, cw := p.Input, p.Input
	if p.CacheReadInput != nil {
		cr = *p.CacheReadInput
	}
	if p.CacheWriteInput != nil {
		cw = *p.CacheWriteInput
	}
	uncached := max(t.Input-t.CacheRead-t.CacheWrite, 0)
	return (float64(uncached)*p.Input + float64(t.CacheRead)*cr + float64(t.CacheWrite)*cw + float64(t.Output)*p.Output) / 1e6
}
