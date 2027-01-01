package access

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// HiddenProjectsCTE is the with query hidden_projects, the projects that are private or being prepared to be private.
// A statement that holds ProtectedProjectsSQL names it once, so that it reads them once for all of its rows. A request under the row policies finds no hidden project in it, so a statement with it runs on the server's own pool.
const HiddenProjectsCTE = Marker + `HiddenProjectsCTE */ hidden_projects as materialized (
		select p.key from public.projects p where ` + store.HiddenProjectSQL + `
	)`

// ProtectedProjects is the answer of ProtectedProjectsSQL for one item.
type ProtectedProjects struct {
	// Keys is the hidden projects that protect the item, sorted by bytes.
	Keys []string
	// Undecided says that the item's row does not name all of its projects yet. Keys holds those that it names.
	Undecided bool
}

// ProtectedProjectsSQL is two columns, the Keys and the Undecided of ProtectedProjects, of an item whose protection is
// stored in the given columns: its project, its owner where it has no project, its second projects and those of the
// words that it copied. A row for readers of every project (store.EveryProjectTarget) is protected by each hidden one.
func ProtectedProjectsSQL(project, owner, targets, copied string) string {
	return fragment("ProtectedProjectsSQL", fmt.Sprintf(`array(
			select hidden.key from hidden_projects hidden
			where hidden.key = %[1]s or hidden.key = any(%[3]s || %[4]s) or '`+store.EveryProjectTarget+`' = any(%[3]s || %[4]s)
			order by hidden.key collate "C"
		), (%[1]s is null and %[2]s is null or %[3]s is null or %[4]s is null
			or array_position(%[3]s || %[4]s, null) is not null or '`+store.NobodyTarget+`' = any(%[3]s || %[4]s))`,
		project, owner, targets, copied))
}

// AddTo is event, the JSON object of an event with at least one member, with Keys as its member
// contracts.ProtectedProjectsField. An event that no hidden project protects stays as it is.
func (p ProtectedProjects) AddTo(event string) string {
	if len(p.Keys) == 0 {
		return event
	}
	keys, _ := json.Marshal(p.Keys)
	return strings.TrimSuffix(event, "}") + `,"` + contracts.ProtectedProjectsField + `":` + string(keys) + "}"
}
