package contracts

import (
	"slices"
	"strings"
	"testing"
)

func TestParseVerificationAppIDs(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, raw string
		want      []string
		invalid   bool
	}{
		{name: "blank", raw: "  \t"},
		{name: "one ID", raw: " 5341305 ", want: []string{"5341305"}},
		{name: "cutover order", raw: " 5341305, 5341240 ", want: []string{"5341305", "5341240"}},
		{name: "zero", raw: "0", invalid: true},
		{name: "leading zero", raw: "0432", invalid: true},
		{name: "negative", raw: "-432", invalid: true},
		{name: "nondecimal", raw: "5341305, x", invalid: true},
		{name: "empty entry", raw: "5341305, ", invalid: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ids, err := ParseVerificationAppIDs(row.raw)
			if row.invalid {
				if err == nil || !strings.Contains(err.Error(), VerificationAppIDsSetting) || ids != nil {
					t.Fatalf("got %v, %v; want a refusal naming the setting and no App IDs", ids, err)
				}
				return
			}
			if err != nil || !slices.Equal(ids, row.want) {
				t.Fatalf("got %v, %v; want %v", ids, err, row.want)
			}
		})
	}
}
