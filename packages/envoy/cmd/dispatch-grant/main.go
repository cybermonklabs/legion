// Command dispatch-grant writes the NATS grant of Dispatch's user, natsgrant.Dispatch for the
// machine id machineID names, as the JSON document dispatch-grant.json that each legion-envoy-v*
// release carries beside its archives from the release that added this command on, and that
// .github/workflows/dispatch-grant-backfill.yaml puts on earlier ones:
//
//	dispatch-grant [<path>]
//
// It writes the document to <path>, or to standard output when no path is given. The document is
// an object with two keys, publish and subscribe, and each is an object with two keys, allow and
// deny, each a list of strings: the Publish, PublishDeny, Subscribe and SubscribeDeny lists of
// natsgrant.Permissions. Each list is sorted, each entry keeps the text the list holds (a
// subscribe entry keeps its queue group after its space), and an empty list is written as [].
// Go's encoder writes it with two-space indents and no HTML escaping, so a > stays as the grant
// writes it, and one newline ends it. So one grant has one rendering, and two releases' documents
// are equal exactly when their grants are.
//
// .github/workflows/release-envoy-listener.yaml renders it at the release's own commit, in its
// dispatch_grant job. .github/workflows/dispatch-grant-backfill.yaml renders it for the releases
// made before that job, each at its own commit, with this file put beside that commit's natsgrant.
// So this file uses only natsgrant.Dispatch and natsgrant.Permissions, whose shapes those releases
// share, and nothing else of the module.
//
// A usage error exits 2, and a failed write exits 1.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/sjawhar/envoy/natsgrant"
)

// machineID is the machine id the document renders Dispatch's grant for. Dispatch's grant holds
// it in the entries of the listener beside envoy-dispatch: that listener's durable, its
// listener-state keys and its queue group. One fixed id makes two releases' documents differ only
// where their grants do.
const machineID = "dispatch"

// grantDocument is the document's shape: the two directions, in the order the document writes them.
type grantDocument struct {
	Publish   direction `json:"publish"`
	Subscribe direction `json:"subscribe"`
}

// direction is one direction of a grant: the subjects allowed, then the subjects denied.
type direction struct {
	Allow []string `json:"allow"`
	Deny  []string `json:"deny"`
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run writes the document for natsgrant.Dispatch(machineID, natsgrant.DispatchIntake{}), the grant
// a hub's static Dispatch user holds, to the path args name, or to stdout
// when args are empty, and returns the exit status.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) > 1 {
		fmt.Fprintln(stderr, "usage: dispatch-grant [<path>]")
		return 2
	}
	document, err := render(natsgrant.Dispatch(machineID, natsgrant.DispatchIntake{}))
	if err == nil {
		if len(args) == 1 {
			err = os.WriteFile(args[0], document, 0o644)
		} else {
			_, err = stdout.Write(document)
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "dispatch-grant: %v\n", err)
		return 1
	}
	return 0
}

// render is grant's document, as the package comment describes it.
func render(grant natsgrant.Permissions) ([]byte, error) {
	document := grantDocument{
		Publish:   direction{Allow: sorted(grant.Publish), Deny: sorted(grant.PublishDeny)},
		Subscribe: direction{Allow: sorted(grant.Subscribe), Deny: sorted(grant.SubscribeDeny)},
	}
	var written bytes.Buffer
	encoder := json.NewEncoder(&written)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(document); err != nil {
		return nil, err
	}
	return written.Bytes(), nil
}

// sorted is a sorted copy of list that is never nil, so an empty list encodes as [] and not null.
func sorted(list []string) []string {
	copied := append(make([]string, 0, len(list)), list...)
	slices.Sort(copied)
	return copied
}
