package main

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/rolemove"
)

func TestEachEndThatIsNotDoneHasACodeAndANextStep(t *testing.T) {
	t.Parallel()
	ends := rolemove.Ends()
	require.Contains(t, ends, rolemove.EndDone)
	require.Contains(t, ends, rolemove.EndUnanswered)
	for _, end := range ends {
		if end == rolemove.EndDone {
			continue
		}
		result := resultOf[end]
		require.NotZero(t, result.code, end)
		require.NotEmpty(t, nextStep[result], end)
	}
}
