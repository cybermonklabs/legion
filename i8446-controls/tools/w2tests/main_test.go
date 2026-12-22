package main

import (
	"reflect"
	"testing"
)

func TestEverySpecOccurrenceIsKept(t *testing.T) {
	names, lines := specNames([]byte("TestFirst TestFirst\n<TestName> TestSecond\nTestFirst\n"))
	if !reflect.DeepEqual(names, []string{"TestFirst", "TestName", "TestSecond"}) {
		t.Fatalf("names = %#v", names)
	}
	if !reflect.DeepEqual(lines["TestFirst"], []int{1, 1, 3}) {
		t.Fatalf("occurrences = %#v", lines["TestFirst"])
	}
	if got := moduleOf("packages/envoy/infra/x_test.go", []string{"packages/envoy/infra", "packages/envoy"}); got != "packages/envoy/infra" {
		t.Fatalf("module = %q", got)
	}
}
