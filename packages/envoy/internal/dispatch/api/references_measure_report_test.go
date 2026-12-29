package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testcleanup"
)

type refsMeasureRun struct {
	Test       string                    `json:"test"`
	Head       string                    `json:"head"`
	Started    time.Time                 `json:"started"`
	Ended      time.Time                 `json:"ended"`
	GoVersion  string                    `json:"go_version"`
	GOMAXPROCS int                       `json:"gomaxprocs"`
	Census     refsMeasureCensus         `json:"census"`
	Readers    []refsMeasureReaderRecord `json:"readers"`
	Unfired    []string                  `json:"unfired_variants,omitempty"`
	Input      refsMeasureInput          `json:"input"`
}

type refsMeasureCatalogEntry struct {
	ID   string `json:"id"`
	Part string `json:"part"`
	SQL  string `json:"sql"`
}

type refsMeasureOut struct {
	t                               *testing.T
	reads, statements, run, summary *os.File
	encoder                         *json.Encoder
	catalog                         map[string]refsMeasureStatement
	kept                            []refsMeasureRead
}

func openRefsMeasureOut(t *testing.T, prefix string) *refsMeasureOut {
	t.Helper()
	out := &refsMeasureOut{
		t:          t,
		reads:      refsMeasureCreate(t, prefix+".reads.jsonl"),
		statements: refsMeasureCreate(t, prefix+".statements.jsonl"),
		run:        refsMeasureCreate(t, prefix+".run.json"),
		summary:    refsMeasureCreate(t, prefix+".md"),
		catalog:    map[string]refsMeasureStatement{},
	}
	out.encoder = json.NewEncoder(out.reads)
	return out
}

func refsMeasureCreate(t *testing.T, path string) *os.File {
	t.Helper()
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		t.Fatalf("create %s, which no earlier run may hold: %v", path, err)
	}
	testcleanup.Add(t, func() { _ = file.Close() })
	return file
}

func (o *refsMeasureOut) keep(head string, read refsMeasureRead) error {
	o.t.Helper()
	if err := read.unemulated(); err != nil {
		return err
	}
	read.Head = head
	if err := o.encoder.Encode(read); err != nil {
		o.t.Fatalf("write a read of %s to %s: %v", read.Key, o.reads.Name(), err)
	}
	for _, statement := range read.Statements {
		if _, held := o.catalog[statement.ID]; !held {
			o.catalog[statement.ID] = statement
		}
	}
	read.Statements = nil
	o.kept = append(o.kept, read)
	return nil
}

func (o *refsMeasureOut) finish(run refsMeasureRun) {
	o.t.Helper()
	encodedRun, err := json.MarshalIndent(run, "", "  ")
	if err != nil {
		o.t.Fatalf("encode the run's record: %v", err)
	}
	var catalog bytes.Buffer
	encoder := json.NewEncoder(&catalog)
	encoder.SetEscapeHTML(false)
	for _, id := range slices.Sorted(maps.Keys(o.catalog)) {
		statement := o.catalog[id]
		if err := encoder.Encode(refsMeasureCatalogEntry{ID: id, Part: statement.Part, SQL: statement.sql}); err != nil {
			o.t.Fatalf("encode statement %s: %v", id, err)
		}
	}
	summary := refsMeasureSummary(run, o.kept)
	for _, written := range []struct {
		file    *os.File
		content []byte
	}{
		{o.run, append(encodedRun, '\n')},
		{o.statements, catalog.Bytes()},
		{o.summary, []byte(summary)},
	} {
		if _, err := written.file.Write(written.content); err != nil {
			o.t.Fatalf("write %s: %v", written.file.Name(), err)
		}
	}
	for _, file := range []*os.File{o.reads, o.statements, o.run, o.summary} {
		if err := file.Close(); err != nil {
			o.t.Fatalf("close %s: %v", file.Name(), err)
		}
	}
	o.t.Log("\n" + summary)
}

func refsMeasureSummary(run refsMeasureRun, reads []refsMeasureRead) string {
	var report strings.Builder
	fmt.Fprintf(&report, "# %s\n\nHead `%s`. %d private projects and %d restricted members when the run began. "+
		"Each key's first read is its cold read; every later read is warm. Times are in ms, in this process, "+
		"with no HTTP and no authentication.\n\n", run.Test, run.Head, run.Census.PrivateProjects, run.Census.RestrictedMembers)
	report.WriteString(refsMeasureEmulated(run, reads))
	report.WriteString("## Cold reads\n\n" +
		"| Key | Reader | Bound | Status | Total | Links | Loaders | Closure tail | Member load | Encode | ETag | Write |\n" +
		"| --- | --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |\n")
	type series struct{ key, reader, bound string }
	var order []series
	warm := map[series][]refsMeasureRead{}
	for _, read := range reads {
		if read.Cold {
			fmt.Fprintf(&report, "| %s | %s | %s | %d | %.1f | %.1f | %.1f | %.1f | %.1f | %.1f | %.1f | %.1f |\n",
				read.Key, read.Reader, read.Bound, read.Status, read.TotalMS, read.Parts.LinksOut+read.Parts.LinksIn,
				read.Parts.Loaders, read.Parts.ClosureTail, read.Parts.MemberLoad, read.Stages.Encode, read.Stages.ETag, read.Stages.Write)
			continue
		}
		at := series{read.Key, read.Reader, read.Bound}
		if _, seen := warm[at]; !seen {
			order = append(order, at)
		}
		warm[at] = append(warm[at], read)
	}
	report.WriteString("\n## Warm reads\n\nPercentiles are of the reads that answered 200; the ≤ 300 ms column counts those among every warm read of the row.\n\n" +
		"| Key | Reader | Bound | n | 200 | 503 | Other | p50 | p95 | p99 | Max | ≤ 300 ms | No links p50 | No links p95 | Links p50 | Loaders p50 | Closure tail p50 | Member load p50 | Encode p50 | ETag p50 | Write p50 |\n" +
		"| --- | --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |\n")
	for _, at := range order {
		var answered, unavailable, other, fast int
		var totals, withoutLinks, links, loaders, tails, memberLoads, encodes, etags, writes []float64
		for _, read := range warm[at] {
			switch read.Status {
			case http.StatusOK:
				answered++
				if read.TotalMS <= refsMeasureFastEnough {
					fast++
				}
				totals = append(totals, read.TotalMS)
				withoutLinks = append(withoutLinks, read.Parts.WithoutLinks)
				links = append(links, read.Parts.LinksOut+read.Parts.LinksIn)
				loaders = append(loaders, read.Parts.Loaders)
				tails = append(tails, read.Parts.ClosureTail)
				memberLoads = append(memberLoads, read.Parts.MemberLoad)
				encodes = append(encodes, read.Stages.Encode)
				etags = append(etags, read.Stages.ETag)
				writes = append(writes, read.Stages.Write)
			case http.StatusServiceUnavailable:
				unavailable++
			default:
				other++
			}
		}
		fmt.Fprintf(&report, "| %s | %s | %s | %d | %d | %d | %d | %s | %s | %s | %s | %d/%d | %s | %s | %s | %s | %s | %s | %s | %s | %s |\n",
			at.key, at.reader, at.bound, len(warm[at]), answered, unavailable, other,
			refsMeasureAt(totals, .50), refsMeasureAt(totals, .95), refsMeasureAt(totals, .99), refsMeasureAt(totals, 1),
			fast, len(warm[at]),
			refsMeasureAt(withoutLinks, .50), refsMeasureAt(withoutLinks, .95), refsMeasureAt(links, .50), refsMeasureAt(loaders, .50),
			refsMeasureAt(tails, .50), refsMeasureAt(memberLoads, .50), refsMeasureAt(encodes, .50), refsMeasureAt(etags, .50),
			refsMeasureAt(writes, .50))
	}
	return report.String()
}

func refsMeasureEmulated(run refsMeasureRun, reads []refsMeasureRead) string {
	fired := map[string]int{}
	var warmHits, warmMisses int64
	for _, read := range reads {
		for name, count := range read.Variants {
			fired[name] += count
		}
		if !read.Cold {
			warmHits += read.NameHits
			warmMisses += read.NameMisses
		}
	}
	var line strings.Builder
	line.WriteString("Emulated:")
	for _, variant := range run.Input.Variants {
		fmt.Fprintf(&line, " variant %q sent %d times;", variant.Name, fired[variant.Name])
	}
	if run.Input.Emulate.ListFormScopes {
		fmt.Fprintf(&line, " %s sent %d times; %s sent %d times;",
			refsMeasureListFormAsks, fired[refsMeasureListFormAsks], refsMeasureListFormMessages, fired[refsMeasureListFormMessages])
	}
	if run.Input.Emulate.NameCache {
		fmt.Fprintf(&line, " names from the filled cache, %d hits and %d misses over the warm reads;", warmHits, warmMisses)
	}
	if line.Len() == len("Emulated:") {
		return "Emulated: nothing; today's code as built.\n\n"
	}
	return strings.TrimSuffix(line.String(), ";") + ".\n\n"
}

func refsMeasureAt(values []float64, fraction float64) string {
	if len(values) == 0 {
		return "-"
	}
	return fmt.Sprintf("%.1f", readSizePercentile(slices.Sorted(slices.Values(values)), fraction))
}
