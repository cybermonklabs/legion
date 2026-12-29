package pmdoc

import (
	"reflect"
	"testing"
)

func TestAuthoredTextWithoutKeepsTheUndeletedRuns(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		want, gone AuthoredText
		left       AuthoredText
	}{
		{"nothing removed", AuthoredText{"a": {{From: 0, To: 4}}}, nil, AuthoredText{"a": {{From: 0, To: 4}}}},
		{"whole block removed", AuthoredText{"a": {{From: 0, To: 4}}, "b": {{From: 4, To: 9}}}, AuthoredText{"a": {{From: 0, To: 4}}}, AuthoredText{"b": {{From: 4, To: 9}}}},
		{"one phrase removed", AuthoredText{"a": {{From: 0, To: 10}}}, AuthoredText{"a": {{From: 3, To: 6}}}, AuthoredText{"a": {{From: 0, To: 3}, {From: 6, To: 10}}}},
		{"another block's clocks", AuthoredText{"a": {{From: 0, To: 4}}}, AuthoredText{"b": {{From: 0, To: 4}}}, AuthoredText{"a": {{From: 0, To: 4}}}},
		{"all removed", AuthoredText{"a": {{From: 0, To: 4}}}, AuthoredText{"a": {{From: 0, To: 2}, {From: 2, To: 4}}}, AuthoredText{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := row.want.Without(row.gone); !reflect.DeepEqual(got, row.left) {
				t.Fatalf("remaining=%v, want %v", got, row.left)
			}
		})
	}
}
