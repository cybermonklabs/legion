package forms_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/forms"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
)

func TestAnEndByAMoveRepeatsTheListOfWhateverStoodLast(t *testing.T) {
	t.Parallel()
	for _, row := range everyKind(t) {
		t.Run(row.name, func(t *testing.T) {
			write := mailrules.BeginListWrite(mailrules.NewListWriteFacts{Finished: row.want, LogID: logA, WriteID: newWrite, Kind: "move_end", LogLast: 90300})
			want := with(t, row.body, fields{"ended": `"move"`, "left_by": `12`, "handover": ``, "sign_in": `false`, "first_seq": ``, "first_write": ``})
			if row.want.Kind == "handover" && decoded(t, row.body).Topics == nil {
				want = with(t, want, fields{"topics": `[]`})
			}
			require.JSONEq(t, want, sent(t, write, forms.MoveEnd(decoded(t, row.body), 12)))
		})
	}
}
