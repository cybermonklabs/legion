//go:build testhooks

package apitest

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

func TestARowThatAListHoldsAlreadyIsRefusedByName(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		held  map[string]int
		added []map[string]int
	}{
		{"the list holds the row", map[string]int{"GET /held": 1}, []map[string]int{{"GET /held": 2}}},
		{"one module adds the row twice", map[string]int{}, []map[string]int{{"GET /held": 1}, {"GET /held": 2}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				said := fmt.Sprint(recover())
				if !strings.Contains(said, "readDrives") || !strings.Contains(said, "GET /held") {
					t.Errorf("AddRows said %q, want a panic that names readDrives and GET /held", said)
				}
				if tc.held["GET /held"] > 1 {
					t.Errorf("the refused row replaced the one that stood: %v", tc.held)
				}
			}()
			AddRows(tc.held, "readDrives", tc.added...)
		})
	}
}

func TestAddedRowsJoinTheList(t *testing.T) {
	t.Parallel()
	held := map[string]int{"GET /held": 1}
	AddRows(held, "readDrives", map[string]int{"GET /one": 2}, map[string]int{"GET /two": 3})
	if want := map[string]int{"GET /held": 1, "GET /one": 2, "GET /two": 3}; !maps.Equal(held, want) {
		t.Errorf("the list holds %v, want %v", held, want)
	}

	rows := []string{"first"}
	AppendRows(&rows, []string{"second", "third"})
	if want := []string{"first", "second", "third"}; !slices.Equal(rows, want) {
		t.Errorf("the list holds %v, want %v", rows, want)
	}
}

func TestModuleRowsFollowTheOrderOfTheModuleNames(t *testing.T) {
	t.Parallel()
	byModule := map[string]string{"posts": "3", "agents": "1", "graph": "2"}
	for range 20 {
		if got := slices.Collect(InModuleOrder(byModule)); !slices.Equal(got, []string{"1", "2", "3"}) {
			t.Fatalf("InModuleOrder gave %v, want the rows of agents, graph and posts", got)
		}
	}
}
