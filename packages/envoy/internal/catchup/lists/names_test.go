package lists

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
)

func TestAStatedNameKeepsWhatStandsWithIt(t *testing.T) {
	t.Parallel()
	held, err := stores.DecodeReplaced([]byte(`{"v":1,"sessions":[{"session":"ses_b","since":10,"back_by":7,"later":true}],"left_out":3,"left_out_since":5,"newer":1}`))
	require.NoError(t, err)

	same, changed := addNames("ses_a", held, []string{"ses_b"}, []string{"ses_b"}, 20)
	require.False(t, changed)
	require.Equal(t, held, same)

	next, changed := addNames("ses_a", held, []string{"ses_c", "ses_b"}, []string{"ses_d"}, 20)
	require.True(t, changed)
	body, err := stores.EncodeReplaced(next)
	require.NoError(t, err)
	require.JSONEq(t, `{"v":1,"sessions":[{"session":"ses_c","since":20},{"session":"ses_b","since":10,"back_by":7,"later":true},{"session":"ses_d","since":10}],"left_out":3,"left_out_since":5,"newer":1}`, string(body))
}
