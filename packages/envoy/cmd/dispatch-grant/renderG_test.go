// Scratch for INFRA-9600 (INFRA-9487 Task G, TaskGC.RenderG, G render), not for merge. TestRenderG writes, for
// this commit, the files of TaskGC.Render70's cmd/render70 (listener-grant.json, entries.json,
// family-rows.json, protected-consumers.json) and this command's own two documents
// (real-dispatch-grant.json, real-listener-grant.json) into $TEST_UNDECLARED_OUTPUTS_DIR/renderG,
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

// grants.json is natsgrant.Grants with Builders' own fixture input, each grant as built; builders.json is
// natsgrant.Builders, each grant with the family denies FamilyDeny adds (no protected-consumer deny).
// renderGExtra holds the documents that only some commits can write (renderg_staged_test.go adds
// dispatch-grant-staged.json where natsgrant.DispatchStaged exists).
var renderGExtra = map[string]func() ([]byte, error){}

type renderGEntry struct {
	Entry              string         `json:"entry"`
	Error              string         `json:"error,omitempty"`
	Name               string         `json:"name,omitempty"`
	Families           int            `json:"families"`
	Document           *grantDocument `json:"document,omitempty"`
	Issued             *grantDocument `json:"issued,omitempty"`
	IssuedOperatorMade *grantDocument `json:"issuedOperatorMade,omitempty"`
}

var (
	renderGProjects = []string{"EXAMPLE", "OTHER"}
	renderGMachines = []string{"dispatch", "example-listener", "other-listener"}
	renderGKinds    = []string{"dispatch-listener", "listener", "webhook-listener", "edge-listener"}
)

func renderGText(kind, machine string) string {
	scope := "*"
	if kind == "edge-listener" {
		scope = "EXAMPLE"
	}
	return kind + "/" + machine + "/" + scope + "=system:serviceaccount:example:listener"
}

func TestRenderG(t *testing.T) {
	base := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if base == "" {
		base = t.TempDir()
	}
	dir := filepath.Join(base, "renderG")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	files, err := renderGFiles()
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
	for name, write := range renderGExtra {
		document, err := write()
		if err != nil {
			t.Fatal(err)
		}
		files[name] = document
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dir, name), files[name], 0o644); err != nil {
			t.Fatal(err)
		}
		fmt.Printf("RENDERG FILE %s bytes %d sha256 %x\n", name, len(files[name]), sha256.Sum256(files[name]))
	}
	for _, name := range names {
		fmt.Printf("RENDERG BEGIN %s\n", name)
		if _, err := os.Stdout.Write(files[name]); err != nil {
			t.Fatal(err)
		}
		fmt.Printf("RENDERG END %s\n", name)
	}
	fmt.Printf("RENDERG DIR %s\n", dir)
}

func renderGFiles() (map[string][]byte, error) {
	protected, err := natsgrant.NewProtectedConsumers(renderGProjects, renderGMachines)
	if err != nil {
		return nil, err
	}
	documents := map[string]grantDocument{}
	var entries []renderGEntry
	texts := []string{renderGText("dispatch", "example-listener")}
	for _, kind := range renderGKinds {
		texts = append(texts, renderGText(kind, "example-listener"))
	}
	texts = append(texts, renderGText("dispatch", "dispatch"), renderGText("dispatch-listener", "dispatch"))
	seen := map[string]bool{"dispatch": true, "dispatch-listener": true, "listener": true, "webhook-listener": true, "edge-listener": true}
	kinds := []string{}
	for _, kind := range config.NATSServiceKinds() {
		kinds = append(kinds, string(kind))
	}
	if !slices.Contains(kinds, "cutover-operator") {
		kinds = append(kinds, "cutover-operator")
	}
	for _, kind := range kinds {
		if seen[kind] {
			continue
		}
		scope := "*"
		if kind == "proof-frontier" {
			scope = "EXAMPLE"
		}
		texts = append(texts, kind+"/-/"+scope+"=system:serviceaccount:example:listener")
	}
	for index, text := range texts {
		result := renderGDecide(text, protected)
		entries = append(entries, result)
		if index >= 1 && index <= len(renderGKinds) && result.Document != nil {
			documents[renderGKinds[index-1]] = *result.Document
		}
	}
	grants, err := natsgrant.Grants("ses_fixture", []string{"fixture"}, []string{"FIXTURE"}, []string{"fixture"}, "system:serviceaccount:fixture:daemon")
	if err != nil {
		return nil, err
	}
	grantDocuments := map[string]grantDocument{}
	for label, grant := range grants {
		grantDocuments[label] = renderGIssued(grant)
	}
	builderDocuments := map[string]grantDocument{}
	for _, builder := range natsgrant.Builders() {
		name := builder.Name
		for index := 2; ; index++ {
			if _, taken := builderDocuments[name]; !taken {
				break
			}
			name = fmt.Sprintf("%s#%d", builder.Name, index)
		}
		builderDocuments[name] = renderGIssued(builder.Grant)
	}
	values := map[string]any{
		"grants.json":              grantDocuments,
		"builders.json":            builderDocuments,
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

func renderGDecide(text string, protected *natsgrant.ProtectedConsumers) (result renderGEntry) {
	result = renderGEntry{Entry: text}
	defer func() {
		if caught := recover(); caught != nil {
			result = renderGEntry{Entry: text, Error: fmt.Sprintf("panic: %v", caught)}
		}
	}()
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
		issued := renderGIssued(natsgrant.FamilyDeny(protected.Deny(decision.Grant, decision.Owner), decision.Families))
		if made {
			result.IssuedOperatorMade = &issued
			continue
		}
		document := documentOf(decision.Grant)
		result.Name, result.Families, result.Document, result.Issued = decision.Name, int(decision.Families), &document, &issued
	}
	return result
}

func renderGIssued(grant natsgrant.Permissions) grantDocument {
	return grantDocument{
		Publish:   direction{Allow: renderGDistinct(grant.Publish), Deny: renderGDistinct(grant.PublishDeny)},
		Subscribe: direction{Allow: renderGDistinct(grant.Subscribe), Deny: renderGDistinct(grant.SubscribeDeny)},
	}
}

func renderGDistinct(list []string) []string {
	copied := sorted(list)
	copied = slices.Compact(copied)
	return slices.DeleteFunc(copied, func(subject string) bool { return subject == "" })
}
