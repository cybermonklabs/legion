// Scratch for INFRA-9600 (INFRA-9487 Task G, TaskGC.Render83), not for merge. TestRender83 writes, for
// this commit, the files of TaskGC.Render70's cmd/render70 (listener-grant.json, entries.json,
// family-rows.json, protected-consumers.json) and this command's own two documents
// (real-dispatch-grant.json, real-listener-grant.json) into $TEST_UNDECLARED_OUTPUTS_DIR/render83,
// and prints each file, framed, into the test log. The listener document is decided by
// natscallout.Decide (the auth service's own decision function), and each entry's grant as the auth
// service issues it: natsgrant.FamilyDeny(protected.Deny(grant, owner), families), as callout.go's
// issued does.
package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

type render83Entry struct {
	Entry              string         `json:"entry"`
	Error              string         `json:"error,omitempty"`
	Name               string         `json:"name,omitempty"`
	Families           int            `json:"families"`
	Document           *grantDocument `json:"document,omitempty"`
	Issued             *grantDocument `json:"issued,omitempty"`
	IssuedOperatorMade *grantDocument `json:"issuedOperatorMade,omitempty"`
}

var (
	render83Projects = []string{"EXAMPLE", "OTHER"}
	render83Machines = []string{"dispatch", "example-listener", "other-listener"}
	render83Kinds    = []string{"dispatch-listener", "listener", "webhook-listener", "edge-listener"}
)

func render83Text(kind, machine string) string {
	scope := "*"
	if kind == "edge-listener" {
		scope = "EXAMPLE"
	}
	return kind + "/" + machine + "/" + scope + "=system:serviceaccount:example:listener"
}

func TestRender83(t *testing.T) {
	base := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if base == "" {
		base = t.TempDir()
	}
	dir := filepath.Join(base, "render83")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	files, err := render83Files()
	if err != nil {
		t.Fatal(err)
	}
	dispatchDocument, err := render(natsgrant.Dispatch(machineID, natslayout.StoreAccountWords()))
	if err != nil {
		t.Fatal(err)
	}
	listenersDocument, err := renderListeners()
	if err != nil {
		t.Fatal(err)
	}
	files["real-dispatch-grant.json"] = dispatchDocument
	files["real-listener-grant.json"] = listenersDocument
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dir, name), files[name], 0o644); err != nil {
			t.Fatal(err)
		}
		fmt.Printf("RENDER83 FILE %s bytes %d sha256 %x\n", name, len(files[name]), sha256.Sum256(files[name]))
	}
	for _, name := range names {
		fmt.Printf("RENDER83 BEGIN %s\n", name)
		if _, err := os.Stdout.Write(files[name]); err != nil {
			t.Fatal(err)
		}
		fmt.Printf("RENDER83 END %s\n", name)
	}
	fmt.Printf("RENDER83 DIR %s\n", dir)
}

func render83Files() (map[string][]byte, error) {
	protected, err := natsgrant.NewProtectedConsumers(render83Projects, render83Machines)
	if err != nil {
		return nil, err
	}
	documents := map[string]grantDocument{}
	var entries []render83Entry
	texts := []string{render83Text("dispatch", "example-listener")}
	for _, kind := range render83Kinds {
		texts = append(texts, render83Text(kind, "example-listener"))
	}
	texts = append(texts, render83Text("dispatch", "dispatch"), render83Text("dispatch-listener", "dispatch"))
	for index, text := range texts {
		result := render83Decide(text, protected)
		entries = append(entries, result)
		if index >= 1 && index <= len(render83Kinds) && result.Document != nil {
			documents[render83Kinds[index-1]] = *result.Document
		}
	}
	values := map[string]any{
		"listener-grant.json":      documents,
		"entries.json":             entries,
		"family-rows.json":         natsgrant.RenderFamilyRows(),
		"protected-consumers.json": natsgrant.RenderProtectedConsumers(protected),
	}
	files := map[string][]byte{}
	for name, value := range values {
		data, err := encode(value)
		if err != nil {
			return nil, err
		}
		files[name] = data
	}
	return files, nil
}

func render83Decide(text string, protected *natsgrant.ProtectedConsumers) render83Entry {
	result := render83Entry{Entry: text}
	services, err := config.ParseNATSServices(text, boot.Settings{})
	if err != nil {
		result.Error = "ParseNATSServices: " + err.Error()
		return result
	}
	for _, made := range []bool{false, true} {
		now := time.Now()
		token := func(context.Context, string) (identity.Caller, error) {
			return identity.Caller{Account: services[0].Account, IssuedAt: now, Expiry: now.Add(time.Hour)}, nil
		}
		decision, err := natscallout.Decide(context.Background(), natscallout.Deps{ServiceToken: token, StreamsOperatorMade: made}, services,
			natscallout.Request{User: natscred.ServiceUser, Password: "token", Received: now})
		if err != nil {
			result.Error = fmt.Sprintf("Decide (StreamsOperatorMade %t): %v", made, err)
			return result
		}
		issued := render83Issued(natsgrant.FamilyDeny(protected.Deny(decision.Grant, decision.Owner), decision.Families))
		if made {
			result.IssuedOperatorMade = &issued
			continue
		}
		document := documentOf(decision.Grant)
		result.Name, result.Families, result.Document, result.Issued = decision.Name, int(decision.Families), &document, &issued
	}
	return result
}

func render83Issued(grant natsgrant.Permissions) grantDocument {
	return grantDocument{
		Publish:   direction{Allow: render83Distinct(grant.Publish), Deny: render83Distinct(grant.PublishDeny)},
		Subscribe: direction{Allow: render83Distinct(grant.Subscribe), Deny: render83Distinct(grant.SubscribeDeny)},
	}
}

func render83Distinct(list []string) []string {
	copied := sorted(list)
	copied = slices.Compact(copied)
	return slices.DeleteFunc(copied, func(subject string) bool { return subject == "" })
}
