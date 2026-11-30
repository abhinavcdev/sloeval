package sloeconnector

import (
	"math"
	"strings"
	"testing"
	"time"
)

const tablePrices = `currency: USD
prices:
  - provider: openai
    model: gpt-4o
    effective_from: 2025-01-01
    per_million_tokens: {input: 2.5, output: 10, cache_read_input: 1.25}
  - provider: openai
    model: gpt-4o
    effective_from: 2026-01-01
    per_million_tokens: {input: 2, output: 8}
  - provider: anthropic
    model: claude-sonnet
    match: prefix
    effective_from: 2025-01-01
    per_million_tokens: {input: 3, output: 15, cache_read_input: 0.3, cache_write_input: 3.75}
  - provider: anthropic
    model: claude-sonnet-4-5
    match: prefix
    effective_from: 2025-01-01
    per_million_tokens: {input: 3.5, output: 16}
`

func day(s string) time.Time {
	t, _ := time.Parse(time.DateOnly, s)
	return t
}

func TestLookup(t *testing.T) {
	pt, err := ParsePriceTable([]byte(tablePrices))
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		provider, model string
		at              time.Time
		input           float64
		ok              bool
	}{
		{"openai", "gpt-4o", day("2025-06-01"), 2.5, true},
		{"openai", "gpt-4o", day("2026-02-01"), 2, true},       // later effective date wins
		{"openai", "gpt-4o", day("2024-06-01"), 0, false},      // before any entry
		{"openai", "gpt-4o-mini", day("2025-06-01"), 0, false}, // exact match only
		{"anthropic", "claude-sonnet-4-20250514", day("2025-06-01"), 3, true},
		{"anthropic", "claude-sonnet-4-5-20250929", day("2025-06-01"), 3.5, true}, // longest prefix
		{"other", "gpt-4o", day("2025-06-01"), 0, false},
	}
	for _, tt := range tests {
		p, ok := pt.Lookup(tt.provider, tt.model, tt.at)
		if ok != tt.ok || p.Input != tt.input {
			t.Errorf("Lookup(%s,%s,%s) = %v,%v want input %v,%v", tt.provider, tt.model, tt.at.Format(time.DateOnly), p.Input, ok, tt.input, tt.ok)
		}
	}
}

func TestCost(t *testing.T) {
	cr, cw := 0.3, 3.75
	p := Prices{Input: 3, Output: 15, CacheReadInput: &cr, CacheWriteInput: &cw}
	tests := []struct {
		name string
		tok  Tokens
		want float64
	}{
		{"no cache", Tokens{Input: 1000, Output: 500}, (1000*3 + 500*15) / 1e6},
		// input includes cached tokens (semconv v0.1.0)
		{"cache read", Tokens{Input: 1000, Output: 500, CacheRead: 800}, (200*3 + 800*0.3 + 500*15) / 1e6},
		{"cache write", Tokens{Input: 1000, CacheWrite: 1000}, 1000 * 3.75 / 1e6},
		{"inconsistent counts never go negative", Tokens{Input: 10, CacheRead: 20}, 20 * 0.3 / 1e6},
	}
	for _, tt := range tests {
		if got := p.Cost(tt.tok); math.Abs(got-tt.want) > 1e-12 {
			t.Errorf("%s: cost = %v, want %v", tt.name, got, tt.want)
		}
	}
	plain := Prices{Input: 2, Output: 8}
	if got, want := plain.Cost(Tokens{Input: 100, CacheRead: 100}), 100*2/1e6; math.Abs(got-want) > 1e-12 {
		t.Errorf("cache price defaults to input: %v want %v", got, want)
	}
}

func TestParsePriceTableErrors(t *testing.T) {
	tests := []struct{ name, src, want string }{
		{"currency", "currency: EUR\nprices: []\n", "currency must be USD"},
		{"unknown field", "currency: USD\nprices:\n  - {provider: a, model: b, effective_from: 2025-01-01, cost: 1}\n", "field cost not found"},
		{"date", "currency: USD\nprices:\n  - {provider: a, model: b, effective_from: soon}\n", "effective_from"},
		{"negative", "currency: USD\nprices:\n  - {provider: a, model: b, effective_from: 2025-01-01, per_million_tokens: {input: -1}}\n", "negative"},
		{"match", "currency: USD\nprices:\n  - {provider: a, model: b, match: regex, effective_from: 2025-01-01}\n", "match must be"},
		{"duplicate", "currency: USD\nprices:\n  - {provider: a, model: b, effective_from: 2025-01-01}\n  - {provider: a, model: b, effective_from: 2025-01-01}\n", "duplicates prices[0]"},
		{"missing model", "currency: USD\nprices:\n  - {provider: a, effective_from: 2025-01-01}\n", "provider and model are required"},
	}
	for _, tt := range tests {
		_, err := ParsePriceTable([]byte(tt.src))
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v, want %q", tt.name, err, tt.want)
		}
	}
}

func TestExamplePriceTableParses(t *testing.T) {
	if _, err := LoadPriceTable("examples/prices.example.yaml"); err != nil {
		t.Fatal(err)
	}
}
