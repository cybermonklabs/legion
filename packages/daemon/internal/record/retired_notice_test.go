package record

import (
	"testing"
)

func TestOnlyANoticeThatAsksForNoActIsRetired(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		kind    OutboxKind
		payload string
		retired bool
	}{
		"a merge told to the architect":                          {OutboxKindNotice, `{"kind":"pr-merged","role":"architect"}`, true},
		"a merge forward told to the architect":                  {OutboxKindNotice, `{"kind":"checks-red","role":"architect","phase":"testing"}`, true},
		"a merge forward told to the architect with no phase":    {OutboxKindNotice, `{"kind":"checks-red","role":"architect"}`, true},
		"a merge forward of an accepting issue":                  {OutboxKindNotice, `{"kind":"checks-red","role":"architect","phase":"accepting"}`, false},
		"a missing pull request":                                 {OutboxKindNotice, `{"kind":"pull-request-missing","role":"architect"}`, false},
		"a hold told to the architect":                           {OutboxKindNotice, `{"kind":"held","role":"architect"}`, false},
		"a stopped tree told to the architect":                   {OutboxKindNotice, `{"kind":"tree-stalled","role":"architect"}`, false},
		"a hold with no reason told to the controller":           {OutboxKindControllerNotice, `{"kind":"held","role":"planner"}`, true},
		"an escalated hold told to the controller":               {OutboxKindControllerNotice, `{"kind":"held","role":"planner","reason":"escalated"}`, false},
		"a stopped tree told to the controller":                  {OutboxKindControllerNotice, `{"kind":"tree-stalled"}`, true},
		"an architect's escalation told to the controller":       {OutboxKindControllerNotice, `{"kind":"architect-escalation"}`, false},
		"a role message whose payload holds a retired kind word": {OutboxKindRoleMessage, `{"kind":"pr-merged"}`, false},
		"a payload that does not decode":                         {OutboxKindNotice, `[]`, false},
	} {
		if kind, retired := RetiredNoticeOf(OutboxRow{Kind: row.kind, Issue: "LEGION-208", Payload: []byte(row.payload)}); retired != row.retired {
			t.Errorf("%s: retired = %v as %q, want %v", name, retired, kind, row.retired)
		}
	}
}
