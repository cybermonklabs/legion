package api

import "testing"

func TestCommandTargetWriterOrders(t *testing.T) {
	for _, membership := range []string{"full", "restricted"} {
		for _, change := range []string{"person", "group", "join"} {
			t.Run(membership+"_"+change, func(t *testing.T) {
				workerSessionRace(t, change, membership)
			})
		}
	}
}
