package cli

import (
	"bytes"
	"fmt"
	"slices"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/k8capsule/sloeval/pkg/semconv"
)

// connectorBuckets reads histogram bucket overrides from an OpenTelemetry
// Collector config: connectors.sloe (or sloe/<name>).buckets. Several sloe
// connectors must agree, since one set of rules serves them all.
func connectorBuckets(path string, data []byte) (semconv.Buckets, error) {
	var doc struct {
		Connectors map[string]struct {
			Buckets map[string][]float64 `yaml:"buckets"`
		} `yaml:"connectors"`
	}
	if err := yaml.NewDecoder(bytes.NewReader(data)).Decode(&doc); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	var names []string
	for name := range doc.Connectors {
		if name == "sloe" || strings.HasPrefix(name, "sloe/") {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("%s: no sloe connector under connectors", path)
	}
	sort.Strings(names)
	var first map[string][]float64
	for i, name := range names {
		b := doc.Connectors[name].Buckets
		for k, v := range b {
			if _, ok := semconv.BucketKeys[k]; !ok {
				return nil, fmt.Errorf("%s: connectors.%s.buckets.%s: unknown key", path, name, k)
			}
			if len(v) == 0 || !sort.Float64sAreSorted(v) || len(slices.Compact(slices.Clone(v))) != len(v) {
				return nil, fmt.Errorf("%s: connectors.%s.buckets.%s: boundaries must be non-empty, sorted and unique", path, name, k)
			}
		}
		if i == 0 {
			first = b
			continue
		}
		if !equalBuckets(first, b) {
			return nil, fmt.Errorf("%s: connectors.%s and connectors.%s have different buckets; one set of rules needs one set of boundaries", path, names[0], name)
		}
	}
	return semconv.BucketsFromKeys(first), nil
}

func equalBuckets(a, b map[string][]float64) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if !slices.Equal(v, b[k]) {
			return false
		}
	}
	return true
}
