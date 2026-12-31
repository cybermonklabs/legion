package bus

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestACopyThatReadersReadDifferentlyIsNoHistoricalDispatchMail(t *testing.T) {
	t.Parallel()
	subject := contracts.LegacyAgentSubject("ses_historical_reader")
	_, historical, err := ReadHistoricalDispatchMail(subject, []byte(`{"source":"dispatch","topic":"`+subject+`"}`), nil)
	require.NoError(t, err)
	require.True(t, historical, "control: a copy with no class whose one source key reads dispatch is historical Dispatch mail")
	for name, data := range map[string]string{
		"the source named twice":           `{"source":"agent","Source":"dispatch","topic":"` + subject + `"}`,
		"the source named in another case": `{"Source":"dispatch","topic":"` + subject + `"}`,
		"a __proto__ key":                  `{"source":"dispatch","topic":"` + subject + `","__proto__":{"source":"agent"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, historical, err := ReadHistoricalDispatchMail(subject, []byte(data), nil)
			require.NoError(t, err)
			require.False(t, historical, "a copy that readers read differently is no historical Dispatch mail")
		})
	}
}
