//go:build editorengine

package editorengine

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestCost(t *testing.T) {
	engine, err := New(Config{Instances: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(engine.Close)
	if err := errors.Join(engine.Install(pmdoc.SchemaJSON()), engine.Warm(t.Context())); err != nil {
		t.Fatal(err)
	}
	call := func(body []byte) string {
		answer, err := engine.Call(t.Context(), body)
		if err != nil || strings.HasPrefix(answer, `{"error"`) {
			t.Fatalf("%.200s answers %.400s, %v", body, answer, err)
		}
		return answer
	}
	body := func(request map[string]any) []byte {
		written, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		return written
	}
	doc := func(text string) (json.RawMessage, json.RawMessage) {
		var got struct{ Doc json.RawMessage }
		var blocks struct{ Content []json.RawMessage }
		if err := errors.Join(json.Unmarshal([]byte(call(body(map[string]any{"op": "read", "markdown": text}))), &got), json.Unmarshal(got.Doc, &blocks)); err != nil {
			t.Fatal(err)
		}
		return got.Doc, blocks.Content[0]
	}
	line := "Some *plain* words with **bold** in them, and a [link](https://e.test)."
	page := "## A heading\n\n" + line + "\n\n- one\n- two **three**\n\n| a | b |\n| :--- | ---: |\n| 1 | 2 |\n\n"
	large := strings.Repeat(page, (1<<18)/len(page))
	lineDoc, block := doc(line)
	largeDoc, _ := doc(large)
	for _, shape := range []struct {
		name    string
		request []byte
		times   int
	}{
		{"read, one line", body(map[string]any{"op": "read", "markdown": line}), 1000},
		{"write, one line", body(map[string]any{"op": "write", "doc": lineDoc}), 1000},
		{"edit in one line", body(map[string]any{"op": "edit blocks", "blocks": []any{map[string]any{"block": block, "markdown": line, "changes": []any{map[string]any{"from": 3, "to": 3, "with": "new "}}}}}), 1000},
		{"upload, one line", body(map[string]any{"op": "upload", "parts": []any{map[string]any{"markdown": line, "opens": true, "whole": true}}}), 1000},
		{"read, 256 KiB", body(map[string]any{"op": "read", "markdown": large}), 1},
		{"write, 256 KiB", body(map[string]any{"op": "write", "doc": largeDoc}), 1},
	} {
		for range shape.times * 2 {
			call(shape.request)
		}
		took := make([]float64, 15)
		for at := range took {
			began := time.Now()
			for range shape.times {
				call(shape.request)
			}
			took[at] = float64(time.Since(began).Nanoseconds()) / 1000 / float64(shape.times)
		}
		slices.Sort(took)
		fmt.Printf("TIME %-18s median %10.1f us, least %10.1f, most %10.1f\n", shape.name, took[7], took[0], took[14])
	}
}
