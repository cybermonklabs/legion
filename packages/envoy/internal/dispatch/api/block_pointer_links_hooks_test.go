//go:build testhooks

package api

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

// A pointer and a prose citation of one target are separate edges, each from the block holding
// it: the claim's serves and supports edges from the claim, and the mention from the claim's
// paragraph. Dropping the prose keeps the pointer's edge as it was first written.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process (pmdoctest.UseBlockSchema).
func TestAPointerAndAProseCitationOfOneTargetAreTwoEdges(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.BlockPointerSchema(pmdoc.BlockAttributes{
		{Name: "serves", BlockAttributeSchema: pmdoc.BlockAttributeSchema{Kind: pmdoc.BlockAttributeBlockList, Targets: []string{"requirement"}}},
		{Name: "supports", BlockAttributeSchema: pmdoc.BlockAttributeSchema{Kind: pmdoc.BlockAttributeBlockList}},
	}))
	handler, database := blockIndexHandler(t)
	issue, _ := pointerSpec(t, handler)
	r1 := "dispatch://" + issue.Key + "/spec#b-r1"
	c1 := issue.Key + "/checks-md#c1"
	claim := func(body string) string {
		return ":::claim{#c1 supports=\"" + r1 + "\" serves=\"" + r1 + "\"}\n" + body + "\n:::\n"
	}
	prose := "It holds, per " + r1 + "."
	if response := uploadChecks(t, handler, issue.Key, claim(prose)); response.Code != http.StatusCreated {
		t.Fatalf("upload the claim: status=%d body=%s", response.Code, response.Body.String())
	}
	checks := readChecks(t, database, issue.Key).ID
	paragraph := blockIDsByText(t, handler, checks)[prose]
	if paragraph == "" {
		t.Fatalf("GET …/blocks of checks.md lists no block for %q", prose)
	}
	requireEdgeSources(t, "links to r1", graphEdges(t, handler, url.Values{"to": {r1}}).Edges,
		"serves block "+c1, "supports block "+c1, "mentions block "+issue.Key+"/checks-md#"+paragraph)
	servesVersion := func() int {
		t.Helper()
		for _, row := range readBlockRefs(t, database, checks) {
			if row.BlockID == "c1" && row.Kind == "serves" {
				return row.CreatedVersion
			}
		}
		t.Fatal("checks.md holds no serves row from c1")
		return 0
	}
	if version := servesVersion(); version != 1 {
		t.Fatalf("the serves edge was created at version %d, want 1", version)
	}

	if response := uploadChecks(t, handler, issue.Key, claim("It holds.")); response.Code != http.StatusCreated {
		t.Fatalf("upload the claim without its prose citation: status=%d body=%s", response.Code, response.Body.String())
	}
	requireEdgeSources(t, "links to r1 without the prose citation", graphEdges(t, handler, url.Values{"to": {r1}}).Edges,
		"serves block "+c1, "supports block "+c1)
	if version := servesVersion(); version != 1 {
		t.Fatalf("the serves edge was created at version %d after the prose went, want still 1", version)
	}
}
