package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

//nolint:paralleltest // its two databases and their reads already run side by side (withReferencesAccessArms) to end within a case's 60-second cap, and a test beside it would share their processors.
func TestEachSummaryAndKindClassAnswerToTheSecondReaderIsItsAnswerWithoutTheRowsItMayNotRead(t *testing.T) {
	withReferencesAccessArms(t, apitest.NewReferencesAccessWorld(), func(t *testing.T, full, without referencesAccessArm) {
		compareSummaryAccess(t, full, without)
		requireSummariesHoldTheWholeReads(t, full)
	})
}

//nolint:paralleltest // its two databases and their reads already run side by side (withReferencesAccessArms) to end within a case's 60-second cap, and a test beside it would share their processors.
func TestEachSummaryAndKindClassAnswerIsItsAnswerWithoutTheItemsAnotherReserved(t *testing.T) {
	withReferencesAccessArms(t, apitest.NewReferencesAuthorHalfWorld(), func(t *testing.T, full, without referencesAccessArm) {
		compareSummaryAccess(t, full, without)
		requireSummariesHoldTheWholeReads(t, full)
	})
}

func summaryAccessWholeReads(world *apitest.ReferencesAccessWorld) []apitest.ReferencesAccessRead {
	var reads []apitest.ReferencesAccessRead
	for _, read := range world.Reads() {
		if read.Backlinks && strings.HasPrefix(read.Path, "/api/v1/issues/") && !strings.Contains(read.Path, "?") {
			reads = append(reads, read)
		}
	}
	return reads
}

func summaryAccessReads(world *apitest.ReferencesAccessWorld) []apitest.ReferencesAccessRead {
	var reads []apitest.ReferencesAccessRead
	for _, whole := range summaryAccessWholeReads(world) {
		summary := whole
		summary.Name, summary.Path = whole.Name+" form=summary", whole.Path+"?form=summary"
		reads = append(reads, summary)
		if whole.Of == "issue Y" {
			continue
		}
		for _, direction := range []string{"out", "in"} {
			for _, class := range []string{"deliberate", "mentions"} {
				windows := whole
				windows.Name = fmt.Sprintf("%s direction=%s kind_class=%s order=newest by windows", whole.Name, direction, class)
				windows.Path = whole.Path + "?direction=" + direction + "&kind_class=" + class + "&order=newest"
				windows.Windows = true
				reads = append(reads, windows)
			}
		}
	}
	return reads
}

type summaryAccessSide struct {
	Deliberate json.RawMessage `json:"deliberate"`
	Mentions   json.RawMessage `json:"mentions"`
}

func normalizeSummaryAccess(world *apitest.ReferencesAccessWorld, status int, body []byte) []byte {
	var summary struct {
		Form string            `json:"form"`
		Out  summaryAccessSide `json:"out"`
		In   summaryAccessSide `json:"in"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &summary) != nil || summary.Form != "summary" {
		return world.Normalize(status, body)
	}
	parts := [][]byte{[]byte(summary.Form)}
	for _, side := range []summaryAccessSide{summary.Out, summary.In} {
		parts = append(parts, world.Normalize(status, []byte(`{"items":`+string(side.Deliberate)+`}`)), world.Normalize(status, side.Mentions))
	}
	return bytes.Join(parts, []byte("\n"))
}

func compareSummaryAccess(t *testing.T, full, without referencesAccessArm) {
	t.Helper()
	paired := map[string]apitest.ReferencesAccessRead{}
	for _, read := range summaryAccessReads(without.world) {
		paired[read.Name] = read
	}
	type answer struct {
		status     int
		normalized []byte
	}
	type pair struct {
		read, other   apitest.ReferencesAccessRead
		full, without answer
	}
	var pairs []*pair
	sent := map[string]bool{}
	for _, read := range summaryAccessReads(full.world) {
		other, ok := paired[read.Name]
		if !ok {
			t.Errorf("%s: the world without the second reader's rows sends no read of that name", read.Name)
			continue
		}
		delete(paired, read.Name)
		sent[read.Login] = true
		pairs = append(pairs, &pair{read: read, other: other})
	}
	for _, name := range slices.Sorted(maps.Keys(paired)) {
		t.Errorf("%s: the world without the second reader's rows sends a read the full world does not", name)
	}
	for _, reader := range []string{apitest.ReferencesAccessFirstReader, apitest.ReferencesAccessSecondReader} {
		if !sent[reader] {
			t.Errorf("%s sends none of the reads compared here", reader)
		}
	}
	next := make(chan func(), 2*len(pairs))
	for _, compared := range pairs {
		next <- func() {
			status, body := compared.read.Send(t, full.client)
			compared.full = answer{status, normalizeSummaryAccess(full.world, status, body)}
		}
		next <- func() {
			status, body := compared.other.Send(t, without.client)
			compared.without = answer{status, normalizeSummaryAccess(without.world, status, body)}
		}
	}
	close(next)
	var readers sync.WaitGroup
	for range referencesAccessConcurrentReads {
		readers.Go(func() {
			for read := range next {
				read()
			}
		})
	}
	readers.Wait()
	firstReaderReads, firstReaderDiffers := 0, 0
	for _, compared := range pairs {
		if compared.full.status == 0 || compared.without.status == 0 {
			t.Fatalf("%s failed before its answer, so the two databases are not compared", compared.read.Name)
		}
		for _, normalized := range [][]byte{compared.full.normalized, compared.without.normalized} {
			if bytes.Contains(normalized, []byte("{UNLABELLED")) {
				t.Errorf("%s: the answer names a value no seed label names: %s", compared.read.Name, normalized)
			}
		}
		alike := compared.full.status == compared.without.status && bytes.Equal(compared.full.normalized, compared.without.normalized)
		if compared.read.Login == apitest.ReferencesAccessFirstReader {
			firstReaderReads++
			if !alike {
				firstReaderDiffers++
			}
			continue
		}
		if !alike {
			t.Errorf("%s answers otherwise on the seed than without the rows the second reader may not read: %s",
				compared.read.Name, referencesAccessDifference(
					[]byte(strconv.Itoa(compared.full.status)+" "+string(compared.full.normalized)),
					[]byte(strconv.Itoa(compared.without.status)+" "+string(compared.without.normalized))))
		}
	}
	if firstReaderDiffers == 0 {
		t.Errorf("none of the first reader's %d summary and kind class answers differs between the two databases: the normalizer erases a difference", firstReaderReads)
	}
}

type summaryAccessWhole struct {
	Links      []json.RawMessage `json:"links"`
	LinkedFrom []json.RawMessage `json:"linked_from"`
}

func requireSummariesHoldTheWholeReads(t *testing.T, arm referencesAccessArm) {
	t.Helper()
	for _, whole := range summaryAccessWholeReads(arm.world) {
		status, body := whole.Send(t, arm.client)
		summaryRead := whole
		summaryRead.Path += "?form=summary"
		summaryStatus, summaryBody := summaryRead.Send(t, arm.client)
		if status != http.StatusOK {
			if summaryStatus != status {
				t.Errorf("%s answers %d, and its summary %d", whole.Name, status, summaryStatus)
			}
			continue
		}
		var read summaryAccessWhole
		var summary summaryTestRead
		if err := json.Unmarshal(body, &read); err != nil {
			t.Fatalf("%s: decode %s: %v", whole.Name, body, err)
		}
		if summaryStatus != http.StatusOK || json.Unmarshal(summaryBody, &summary) != nil || summary.Form != "summary" {
			t.Errorf("%s answers its summary %d %s", whole.Name, summaryStatus, summaryBody)
			continue
		}
		outNodes, inNodes, deliberateNodes := map[string]bool{}, map[string]bool{}, map[string]bool{}
		for _, rows := range [][]json.RawMessage{read.Links, read.LinkedFrom} {
			for _, row := range rows {
				if slices.ContainsFunc(summaryTestLink(t, row).Kinds, func(kind string) bool { return kind != "mentions" }) {
					deliberateNodes[summaryTestNode(t, row)] = true
				}
			}
		}
		for _, row := range read.Links {
			outNodes[summaryTestNode(t, row)] = true
		}
		var in []json.RawMessage
		for _, row := range read.LinkedFrom {
			node := summaryTestNode(t, row)
			inNodes[node] = true
			if !outNodes[node] {
				in = append(in, row)
			}
		}
		for _, side := range []struct {
			direction string
			rows      []json.RawMessage
			summary   summaryTestSide
		}{{"out", read.Links, summary.Out}, {"in", in, summary.In}} {
			requireSummarySide(t, arm, whole, side.direction, side.rows, side.summary, inNodes, deliberateNodes)
		}
	}
}

func requireSummarySide(t *testing.T, arm referencesAccessArm, whole apitest.ReferencesAccessRead, direction string,
	rows []json.RawMessage, side summaryTestSide, inNodes, deliberateNodes map[string]bool) {
	t.Helper()
	var deliberate []json.RawMessage
	mentions := map[string]json.RawMessage{}
	for _, row := range rows {
		if deliberateNodes[summaryTestNode(t, row)] {
			deliberate = append(deliberate, row)
		} else {
			mentions[summaryTestNode(t, row)] = row
		}
	}
	name := whole.Name + " form=summary " + direction
	if len(side.Deliberate) != len(deliberate) {
		t.Errorf("%s lists %d deliberate rows, want the whole read's %d", name, len(side.Deliberate), len(deliberate))
	} else {
		for index, row := range side.Deliberate {
			if !bytes.Equal(row.Row, deliberate[index]) {
				t.Errorf("%s lists the deliberate row %d %s, want the whole read's %s", name, index, row.Row, deliberate[index])
			}
		}
	}
	if side.Mentions.Total != len(mentions) || side.Mentions.Limit != 50 || side.Mentions.Offset != 0 || len(side.Mentions.Items) != min(50, len(mentions)) {
		t.Errorf("%s lists %d mentions of %d (limit %d, offset %d), want %d of %d", name, len(side.Mentions.Items), side.Mentions.Total,
			side.Mentions.Limit, side.Mentions.Offset, min(50, len(mentions)), len(mentions))
	}
	var newest []summaryTestRow
	for offset := 0; offset == 0 || offset < len(mentions); offset += 200 {
		read := whole
		read.Path += fmt.Sprintf("?direction=%s&kind_class=mentions&order=newest&limit=200&offset=%d", direction, offset)
		status, body := read.Send(t, arm.client)
		var got page[summaryTestRow]
		if status != http.StatusOK || json.Unmarshal(body, &got) != nil || got.Total != len(mentions) {
			t.Errorf("%s: its newest mentions page at %d answers %d %s, want the total %d", name, offset, status, body, len(mentions))
			return
		}
		newest = append(newest, got.Items...)
	}
	if !slices.EqualFunc(side.Mentions.Items, newest[:min(50, len(newest))], func(left, right summaryTestRow) bool {
		return bytes.Equal(left.Row, right.Row) && left.AlsoReferences == right.AlsoReferences
	}) {
		t.Errorf("%s lists the mentions %v, want the first of its newest mentions page %v", name, summaryTestNodes(t, side.Mentions.Items), summaryTestNodes(t, newest))
	}
	listed := map[string]bool{}
	for _, row := range slices.Concat(side.Deliberate, newest) {
		node := summaryTestNode(t, row.Row)
		if listed[node] {
			t.Errorf("%s lists %s twice", name, node)
		}
		listed[node] = true
		if want, isMention := mentions[node]; isMention && !bytes.Equal(row.Row, want) {
			t.Errorf("%s lists the mention %s, want the whole read's %s", name, row.Row, want)
		}
		if want := direction == "out" && inNodes[node]; row.AlsoReferences != want {
			t.Errorf("%s lists %s with also_references %t, want %t", name, node, row.AlsoReferences, want)
		}
	}
	for node := range mentions {
		if !listed[node] {
			t.Errorf("%s leaves out the mention %s", name, node)
		}
	}
}
