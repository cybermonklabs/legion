//go:build race

package main

import "testing"

const raceEnabled = true

func orderSplits() []orderSplit {
	return []orderSplit{
		{[]func(*testing.T){
			TestTheRelayCountsEveryOrderOfItsOwnAcknowledgementsAtTheRecordsLimitAsTheOracleDoes,
			TestTheRelayCountsEveryOrderOfItsOwnAcknowledgementsAtTheRecordsLimitPartTwoAsTheOracleDoes,
		}, recordsLimitScope(2), recordsLimitCutFloor},
	}
}
