// packages/envoy/cmd/cipher/container.go
//
// "agent-secrets container set": a person stores one of their own credentials in their container,
// <kind>.<the part of their email before its @>, under this machine's login (the broker's operator
// route PUT /v1/operator/containers/{name}, signed by the helper's sign-launcher op, as the machine
// and grant forms are). The broker writes the container with its own store credential, so the
// person needs no grant on the store. groupForms (main.go) dispatches it.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/shellword"
)

// containerStored is PUT /v1/operator/containers/{name}'s answer (api.containerResponse). Tier and
// Reason are the broker's text, held as redact.RemoteText with the record of the write's request
// (Answer.Decode), so a line prints each only as the broker's address lets its answer print.
type containerStored struct {
	Name    string            `json:"name"`
	Created bool              `json:"created"`
	Tier    redact.RemoteText `json:"tier"`
	Served  bool              `json:"served"`
	Reason  redact.RemoteText `json:"reason"`
}

// cmdContainerSet implements "container set NAME [--tier T] [--json]". It reads the broker's
// settings first and refuses a name whose kind the broker does not declare, or a tier that kind
// does not offer, before it asks for the value, so no credential is typed for a write the broker
// would refuse on its shape. It reads the value as `secret set` does and checks it under the
// kind's type as the broker's minter would read it, then sends it in the body of a call the
// helper signs, which carries no value in its URL. --json prints the broker's answer verbatim.
func cmdContainerSet(args []string, stdout, stderr io.Writer) int {
	const form = "container set"
	flagArgs, positional := splitArgs(args, map[string]bool{"tier": true})
	flags := newFlagSet(form, stderr)
	tier := flags.String("tier", "", "the tier to store it at, one the kind offers; the kind's first when unset")
	asJSON := flags.Bool("json", false, jsonFlag)
	if err := flags.Parse(flagArgs); err != nil {
		return exitUsage(err)
	}
	if len(positional) != 1 {
		fmt.Fprintf(stderr, "agent-secrets %s: name one container, <kind>.<you>\n", form)
		return exitUsageError
	}
	name := positional[0]
	dotted, err := policy.ParseDotted(name)
	if err != nil || dotted.Rest != nil {
		fmt.Fprintf(stderr, "agent-secrets %s: a container is named <kind>.<you>: two labels of lowercase letters, digits and single hyphens (the name is not printed)\n", form)
		return exitUsageError
	}
	base, signer, err := machineContext()
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets %s: %v\n", form, err)
		return exitUsageError
	}
	ctx := context.Background()
	c := newClient(base)
	settings, err := c.Settings(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets %s: read the broker's settings: %v\n", form, err)
		return 1
	}
	kind, refusal := containerKindFor(settings, dotted.Kind, *tier)
	if refusal != "" {
		fmt.Fprintf(stderr, "agent-secrets %s: %s\n", form, refusal)
		return exitUsageError
	}
	value, err := readSecretValue(name, shellword.Command("", "container", "set", name), time.Time{}, stderr)
	if err == nil && kind.Type != "" {
		err = checkValueFor(kind.Type, value)
	}
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets %s: %v\n", form, err)
		return exitUsageError
	}
	body, err := json.Marshal(map[string]string{"value": value, "tier": *tier})
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets %s: %v\n", form, err)
		return 1
	}
	answer, err := c.doProof(ctx, signer, "PUT", "/v1/operator/containers/"+name, body)
	if err != nil {
		return operatorFail(stderr, form, c.source(ctx), signer.failure, err)
	}
	if *asJSON {
		writeVerbatim(stdout, answer)
		return 0
	}
	var stored containerStored
	if err := answer.Decode(&stored); err != nil {
		fmt.Fprintf(stderr, "agent-secrets %s: the broker's answer is no container: %v\n", form, err)
		return 1
	}
	made := "stored a new value of"
	if stored.Created {
		made = "made"
	}
	fmt.Fprintf(stdout, "%s %s, at %s tier, at %s\n", made, name, c.baseURL.WordsOf(stored.Tier), c.source(ctx))
	if stored.Served {
		fmt.Fprintf(stdout, "the broker serves %s now\n", name)
		return 0
	}
	fmt.Fprintf(stdout, "the broker does not serve %s yet: %s\n", name, c.baseURL.WordsOf(stored.Reason))
	return 1
}

// containerKindFor is the kind of container settings declare under the name kind, and why a write
// to it at tier would be refused, "" when it would not: a broker that declares no kind writes no
// container, a kind it does not declare names no container, and a tier the kind does not offer is
// one the broker refuses. tier "" is the kind's first.
func containerKindFor(settings Settings, kind, tier string) (policy.ContainerKind, string) {
	if len(settings.PersonContainers) == 0 {
		return policy.ContainerKind{}, "this broker writes no person's container: it declares no container kind"
	}
	i := slices.IndexFunc(settings.PersonContainers, func(k policy.ContainerKind) bool { return k.Kind == kind })
	if i < 0 {
		names := make([]string, len(settings.PersonContainers))
		for j, k := range settings.PersonContainers {
			names[j] = k.Kind
		}
		return policy.ContainerKind{}, "the broker declares no container kind of that name (not printed); its kinds are " + strings.Join(names, ", ")
	}
	declared := settings.PersonContainers[i]
	if tier != "" && !slices.Contains(declared.Tiers, tier) {
		return policy.ContainerKind{}, fmt.Sprintf("a %s container is stored at %s, not %q", declared.Kind, strings.Join(declared.Tiers, " or "), tier)
	}
	return declared, ""
}
