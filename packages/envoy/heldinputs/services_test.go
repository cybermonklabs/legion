package heldinputs

import (
	"reflect"
	"testing"
)

func TestServiceProjectionIsOperationSpecificAndPreservesNamesUnion(t *testing.T) {
	inventory := ServiceInventory{Names: []string{"client", "cipher", "login", "routes"}}
	recovery, err := inventory.Project(ServiceRecovery, ServiceClassification{Turn: []string{"client"}, Protect: []string{"cipher", "login", "routes"}})
	if err != nil {
		t.Fatal(err)
	}
	move, err := inventory.Project(ServiceAccountMove, ServiceClassification{Turn: []string{"client", "cipher"}, Protect: []string{"login", "routes"}})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(recovery.Listed, []string{"cipher", "client", "login", "routes"}) || !reflect.DeepEqual(recovery.Listed, move.Listed) {
		t.Fatal(recovery, move)
	}
	if !reflect.DeepEqual(recovery.Turn, []string{"client"}) || !reflect.DeepEqual(move.Turn, []string{"cipher", "client"}) {
		t.Fatal(recovery, move)
	}
	for _, classification := range []ServiceClassification{
		{Turn: []string{"client"}, Protect: []string{"login", "routes"}},
		{Turn: []string{"client", "cipher"}, Protect: []string{"cipher", "login", "routes"}},
		{Turn: []string{"unknown"}, Protect: []string{"cipher", "client", "login", "routes"}},
	} {
		if _, err := inventory.Project(ServiceRecovery, classification); err == nil {
			t.Fatal("incomplete or overlapping classification accepted")
		}
	}
	if err := inventory.CheckSelecting([]string{"client", "new-selector"}); err == nil {
		t.Fatal("unlisted selecting Service accepted")
	}
	if err := inventory.CheckSelecting([]string{"client"}); err != nil {
		t.Fatal("unapplied declared Service refused", err)
	}
}
