package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

const machineID = "dispatch"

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
	if len(args) > 1 {
		fmt.Fprintln(stderr, "usage: dispatch-grant [<path>]")
		return 2
	}
	document, err := render(natsgrant.Dispatch(machineID, natslayout.StoreAccountWords()))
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

func sorted(list []string) []string {
	copied := append(make([]string, 0, len(list)), list...)
	slices.Sort(copied)
	return copied
}
