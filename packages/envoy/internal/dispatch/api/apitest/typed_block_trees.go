//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func TreeAt(t *testing.T, handler http.Handler, target, path string) json.RawMessage {
	t.Helper()
	if _, held := ValueAt(t, TreesRequest(t, handler, target, false), path); held {
		t.Errorf("GET %s without the header carries %s", target, path)
	}
	tree, held := ValueAt(t, TreesRequest(t, handler, target, true), path)
	if !held {
		t.Fatalf("GET %s with the header carries no %s", target, path)
	}
	return tree
}

func StoredBlockText(t *testing.T, database *store.Store, artifactID, id string) string {
	t.Helper()
	stored, err := refs.CurrentBlockText(context.Background(), database.Pool, artifactID, id)
	if err != nil {
		t.Fatalf("read the stored text of %s of document %s: %v", id, artifactID, err)
	}
	if stored == "" {
		t.Fatalf("the block index records no text for %s of document %s: it is deleted or was never recorded", id, artifactID)
	}
	return stored
}

type FootnotedTreeNode struct {
	Type  string         `json:"type"`
	Attrs map[string]any `json:"attrs"`
	Text  string         `json:"text"`
	Marks []struct {
		Type string `json:"type"`
	} `json:"marks"`
	Content []FootnotedTreeNode `json:"content"`
}

type FootnotedReference struct {
	Label               string
	linked, FollowsLink bool
	Follows             string
}

type footnotedTree struct {
	References  []FootnotedReference
	Text        string
	Definitions int
	StandIns    int
}

func RequireFootnotedTree(t *testing.T, what string, tree json.RawMessage, reference *FootnotedReference, around ...string) {
	t.Helper()
	read := ReadFootnotedTree(t, tree)
	if reference != nil {
		if want := []FootnotedReference{*reference}; !slices.Equal(read.References, want) {
			t.Errorf("%s: the tree's footnote references are %+v, want %+v:\n\t%s", what, read.References, want, tree)
		}
	} else if len(read.References) != 0 {
		t.Errorf("%s: the tree holds the footnote references %+v, want the call as text:\n\t%s", what, read.References, tree)
	}
	for _, words := range around {
		if !strings.Contains(read.Text, words) {
			t.Errorf("%s: the tree's text %q holds no %q:\n\t%s", what, read.Text, words, tree)
		}
	}
	if read.Definitions != 0 || read.StandIns != 0 {
		t.Errorf("%s: the tree holds %d footnote definitions and %d texts of the stand-in's x, want none:\n\t%s",
			what, read.Definitions, read.StandIns, tree)
	}
}

func ReadFootnotedTree(t *testing.T, tree json.RawMessage) footnotedTree {
	t.Helper()
	var root FootnotedTreeNode
	if err := json.Unmarshal(tree, &root); err != nil {
		t.Fatalf("decode the tree %s: %v", tree, err)
	}
	linked := func(node FootnotedTreeNode, inLink bool) bool {
		for _, mark := range node.Marks {
			inLink = inLink || mark.Type == "link"
		}
		return inLink || node.Type == "link"
	}
	var read footnotedTree
	var text strings.Builder
	var walk func(node FootnotedTreeNode, inLink bool)
	walk = func(node FootnotedTreeNode, inLink bool) {
		switch node.Type {
		case "footnote_definition":
			read.Definitions++
		case "text":
			text.WriteString(node.Text)
			if node.Text == "x" {
				read.StandIns++
			}
		}
		for index, child := range node.Content {
			if child.Type == "footnote_reference" {
				reference := FootnotedReference{linked: linked(child, inLink)}
				reference.Label, _ = child.Attrs["label"].(string)
				if index > 0 {
					before := node.Content[index-1]
					reference.Follows, reference.FollowsLink = before.Text, linked(before, inLink)
				}
				read.References = append(read.References, reference)
			}
			walk(child, linked(child, inLink))
		}
	}
	walk(root, false)
	read.Text = text.String()
	return read
}

const (
	CallsDefinedFootnote   = "Read the note[^k1] first."
	FootnoteDefinedOutside = "[^k1]: The note.\n"
)

func ReferenceTargetsOf(references ...string) string {
	query := url.Values{}
	for _, reference := range references {
		query.Add("ref", reference)
	}
	return "/api/v1/reference-targets?" + query.Encode()
}
