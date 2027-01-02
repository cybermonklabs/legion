package forms_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/forms"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
)

func TestAHandoverSaysWhatItRepeats(t *testing.T) {
	t.Parallel()
	for _, row := range everyKind(t) {
		t.Run(row.name, func(t *testing.T) {
			write := mailrules.BeginListWrite(mailrules.NewListWriteFacts{Finished: row.want, LogID: logA, WriteID: newWrite, Kind: "handover", LogLast: 90300})
			ofList := cmp.Or(row.want.OfList, row.first())
			ofWrite := cmp.Or(row.want.OfWrite, mailrules.LastListWrite(&row.want))
			says := fields{
				"to": `"ses_e"`, "since": `1798387200000`, "of_list": fmt.Sprint(ofList), "of_write": quoted(ofWrite),
				"own_end": fmt.Sprint(row.want.Kind == "session_end" || row.want.OwnEnd),
			}
			before := `{}`
			var all map[string]json.RawMessage
			require.NoError(t, json.Unmarshal([]byte(row.body), &all))
			if all["handover"] != nil {
				before = string(all["handover"])
			}
			want := with(t, row.body, fields{"handover": with(t, before, says), "sign_in": `false`, "ended": ``, "first_seq": ``, "first_write": ``})
			require.JSONEq(t, want, sent(t, write, forms.Handover(decoded(t, row.body), write.Entry, "ses_e", 1798387200000)))
		})
	}
}

func TestARenewedHandoverCanLeaveItsTopicsOut(t *testing.T) {
	t.Parallel()
	for _, row := range everyKind(t) {
		if row.want.Kind != "handover" {
			continue
		}
		t.Run(row.name, func(t *testing.T) {
			write := mailrules.BeginListWrite(mailrules.NewListWriteFacts{Finished: row.want, LogID: logA, WriteID: newWrite, Kind: "handover", Renewal: true, TopicsGone: true, LogLast: 90300})
			want := with(t, row.body, fields{"topics": ``, "first_seq": fmt.Sprint(row.first()), "first_write": quoted(write.Entry.FirstWrite), "sign_in": `false`})
			require.JSONEq(t, want, sent(t, write, forms.Again(decoded(t, row.body), write.Entry, logA)))
		})
	}
}
