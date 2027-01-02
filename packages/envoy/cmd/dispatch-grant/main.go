// Command dispatch-grant writes the NATS rights that the auth service of this commit gives, as one of
// the three JSON documents that each legion-envoy-v* release carries, to <path> or to standard output:
//
//	dispatch-grant [<path>]
//	dispatch-grant -listeners [<path>]
//	dispatch-grant -staged [<path>]
//
// The first form writes dispatch-grant.json, the grant of envoy-dispatch's entry in BROKER_NATS_SERVICES
// (natsgrant.ListenerEntry) less natsgrant.DispatchStaged: an object with the keys publish and subscribe,
// each with the sorted lists allow and deny. Dispatch's record in a stack's program records has the same
// form (natsgrant.ParseProgramRecords): a record that copies this document lacks the staged rights, and
// one that also holds the allows of the third document lacks none. The second form writes
// listener-grant.json: an object with one grant of that shape for each kind of BROKER_NATS_SERVICES
// entry that is a listener's (natsgrant.ListenerEntry), by the kind's name in the entry:
// dispatch-listener, for the listener beside envoy-dispatch, edge-listener, listener and
// webhook-listener. The third writes dispatch-grant-staged.json, the grant natsgrant.DispatchStaged in
// the shape of the first, with empty deny lists: what the auth service gives a dispatch entry beyond
// dispatch-grant.json, which a deployment's pin rule counts on the broker's side alone. The flags
// -listeners and -staged exclude each other.
//
// Fixed values stand in for what differs from one deployment to the next, so two releases' documents
// differ only where their grants do. The machine id is dispatch in dispatch-grant.json and
// example-listener in listener-grant.json, and the edge listener serves the one project EXAMPLE. The
// context id in a role service subject is a digest of these values.
//
// No document holds the denies that the auth service adds as it issues a grant.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

const (
	machineID         = natsgrant.DispatchRecordMachineID
	listenerMachineID = "example-listener"
	edgeProject       = "EXAMPLE"
)

type grantDocument struct {
	Publish   direction `json:"publish"`
	Subscribe direction `json:"subscribe"`
}

type direction struct {
	Allow []string `json:"allow"`
	Deny  []string `json:"deny"`
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("dispatch-grant", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprintln(stderr, "usage: dispatch-grant [-listeners | -staged] [<path>]") }
	listeners := flags.Bool("listeners", false, "")
	staged := flags.Bool("staged", false, "")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() > 1 || *listeners && *staged {
		flags.Usage()
		return 2
	}
	var document []byte
	var err error
	switch {
	case *listeners:
		document, err = renderListeners()
	case *staged:
		document, err = renderStaged(natsgrant.DispatchStaged())
	default:
		document, err = renderDispatch()
	}
	if err == nil {
		if flags.NArg() == 1 {
			err = os.WriteFile(flags.Arg(0), document, 0o644)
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

// renderDispatch renders the grant of Dispatch's entry less DispatchStaged, whose allows the entry's
// grant holds beside the rest: a Dispatch release does not require them until a later release moves
// them into natsgrant.Dispatch.
func renderDispatch() ([]byte, error) {
	grant, err := natsgrant.ListenerEntry(natsgrant.KindDispatch, machineID, natslayout.StoreAccountWords(), true, nil)
	if err != nil {
		return nil, err
	}
	staged := natsgrant.DispatchStaged()
	grant.Publish = slices.DeleteFunc(grant.Publish, func(entry string) bool { return slices.Contains(staged.Publish, entry) })
	grant.Subscribe = slices.DeleteFunc(grant.Subscribe, func(entry string) bool { return slices.Contains(staged.Subscribe, entry) })
	return encode(documentOf(grant))
}

func renderStaged(grant natsgrant.Permissions) ([]byte, error) {
	return encode(documentOf(natsgrant.Permissions{Publish: grant.Publish, Subscribe: grant.Subscribe}))
}

func renderListeners() ([]byte, error) {
	documents := map[string]grantDocument{}
	for _, kind := range []string{natsgrant.KindDispatchListener, natsgrant.KindListener, natsgrant.KindWebhookListener, natsgrant.KindEdgeListener} {
		var projects []string
		if kind == natsgrant.KindEdgeListener {
			projects = []string{edgeProject}
		}
		grant, err := natsgrant.ListenerEntry(kind, listenerMachineID, natslayout.StoreAccountWords(), projects == nil, projects)
		if err != nil {
			return nil, err
		}
		documents[kind] = documentOf(grant)
	}
	return encode(documents)
}

func documentOf(grant natsgrant.Permissions) grantDocument {
	return grantDocument{
		Publish:   direction{Allow: sorted(grant.Publish), Deny: sorted(grant.PublishDeny)},
		Subscribe: direction{Allow: sorted(grant.Subscribe), Deny: sorted(grant.SubscribeDeny)},
	}
}

func encode(document any) ([]byte, error) {
	var written bytes.Buffer
	encoder := json.NewEncoder(&written)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(document); err != nil {
		return nil, err
	}
	return written.Bytes(), nil
}

func sorted(list []string) []string {
	copied := append(make([]string, 0, len(list)), list...)
	slices.Sort(copied)
	return copied
}
