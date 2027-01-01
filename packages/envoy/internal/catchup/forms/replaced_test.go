package forms_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/forms"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
)

func TestStoredNamesKeepWhatTheyDoNotKnow(t *testing.T) {
	t.Parallel()
	const body = `{"v":1,"sessions":[{"session":"ses_a","since":3,"future":[1]},{"session":"ses_b","since":2,"back_by":7,"led":true}],
"left_out":4,"left_out_since":1,"closed_at":9,"future":{"keep":true}}`
	stored, err := stores.DecodeReplaced([]byte(body))
	require.NoError(t, err)
	names := forms.Names(stored)
	require.Equal(t, mailrules.Names{
		Sessions: []mailrules.Name{{Session: "ses_a", Since: 3}, {Session: "ses_b", Since: 2, BackBy: 7, Led: true}}, LeftOut: 4, LeftOutSince: 1, ClosedAt: 9,
	}, names)
	written := func(next mailrules.Names) string {
		t.Helper()
		out, err := stores.EncodeReplaced(forms.StoredNames(stored, next))
		require.NoError(t, err)
		return string(out)
	}
	require.JSONEq(t, body, written(names))

	require.JSONEq(t, `{"v":1,"sessions":[{"session":"ses_c","since":5},{"session":"ses_a","since":4,"back_by":8,"led":true,"future":[1]}],"left_out":0,"future":{"keep":true}}`,
		written(mailrules.Names{Sessions: []mailrules.Name{{Session: "ses_c", Since: 5}, {Session: "ses_a", Since: 4, BackBy: 8, Led: true}}}))
	require.JSONEq(t, `{"v":1,"sessions":[],"left_out":0,"future":{"keep":true}}`, written(mailrules.Names{}))
}

func TestAStoredLookKeepsWhatItDoesNotKnow(t *testing.T) {
	t.Parallel()
	const body = `{"v":1,"for":"ses_a","since":5,"former":true,"also":["ses_b"],"over":8,"future":[2]}`
	stored, err := stores.DecodeLook([]byte(body))
	require.NoError(t, err)
	look := forms.Look(stored)
	require.Equal(t, mailrules.Look{For: "ses_a", Since: 5, Former: true, Also: []string{"ses_b"}, Over: 8}, look)
	written := func(next mailrules.Look) string {
		t.Helper()
		out, err := stores.EncodeLook(forms.StoredLook(stored, next))
		require.NoError(t, err)
		return string(out)
	}
	require.JSONEq(t, body, written(look))
	require.JSONEq(t, `{"v":1,"for":"ses_b","since":6,"future":[2]}`, written(mailrules.Look{For: "ses_b", Since: 6}))
}
