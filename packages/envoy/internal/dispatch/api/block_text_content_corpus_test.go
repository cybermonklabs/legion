package api

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestBlockTextContentReadsTheItemCorporaAsTheItemDoes(t *testing.T) {
	t.Parallel()
	for _, corpus := range []struct {
		name  string
		texts []string
		want  corpusCounts
	}{
		{"openers by lines by fences", openerLineFenceTexts(),
			corpusCounts{texts: 1152, cut: 256, empty: 0}},
		{"tabs, containers and nested blocks", tabAndContainerTexts,
			corpusCounts{texts: 66, cut: 56, empty: 0}},
		{"random openers, markers and blank lines", randomItemTexts(7000),
			corpusCounts{texts: 7000, cut: 6947, empty: 636}},
	} {
		t.Run(corpus.name, func(t *testing.T) {
			counts := corpusCounts{texts: len(corpus.texts)}
			var failures []string
			for _, read := range readCorpusTexts(corpus.texts) {
				if read.err != nil {
					t.Fatal(read.err)
				}
				if !read.cut {
					continue
				}
				counts.cut++
				switch read.count {
				case corpusEmpty:
					counts.empty++
				case corpusByRuns:
					counts.byRuns++
				case corpusExact:
					counts.exact++
				case corpusSpanEnds:
					counts.spanEnds++
				case corpusSetAside:
					counts.setAside++
				}
				if read.failure != "" {
					failures = append(failures, read.failure)
				}
			}
			t.Logf("%d texts, %d read as one typed block, %d of those holding only blank lines; %d compared exactly, "+
				"%d compared per node with a text compared run by run (a tab in a text of the item's tree), %d with "+
				"a code span differing at its ends (one space or line ending at each end, either way), %d set aside "+
				"(whitespace-only lines ending a code block that ends the content)",
				counts.texts, counts.cut, counts.empty, counts.exact, counts.byRuns, counts.spanEnds, counts.setAside)
			if counts.texts != corpus.want.texts || counts.cut != corpus.want.cut || counts.empty != corpus.want.empty {
				t.Errorf("the counts are %+v, want %+v", counts, corpus.want)
			}
			if len(failures) > 0 {
				t.Errorf("%d of %d texts read otherwise than the item's own parse reads its block; the first:%s",
					len(failures), counts.cut, strings.Join(failures[:min(len(failures), 5)], ""))
			}
		})
	}
}

type corpusCount int

const (
	corpusFailed corpusCount = iota
	corpusEmpty
	corpusByRuns
	corpusExact
	corpusSpanEnds
	corpusSetAside
)

// corpusRead is what one text of a corpus reads as: whether blockTextContent cuts it, which count
// it adds to, the failure it reports, and the error that stops the corpus.
type corpusRead struct {
	cut     bool
	count   corpusCount
	failure string
	err     error
}

// readCorpusTexts reads each text on GOMAXPROCS goroutines and answers the reads in the texts'
// order, so the counts, the failures and the first error are the ones reading them one by one
// gives.
func readCorpusTexts(texts []string) []corpusRead {
	reads := make([]corpusRead, len(texts))
	var next atomic.Int64
	var readers sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		readers.Go(func() {
			for index := next.Add(1) - 1; index < int64(len(texts)); index = next.Add(1) - 1 {
				reads[index] = readCorpusText(texts[index])
			}
		})
	}
	readers.Wait()
	return reads
}

func readCorpusText(whole string) corpusRead {
	if tree, err := pmdoc.ParseRendering(whole); err != nil || len(tree.Children) != 1 || !pmdoc.IsTypedBlock(tree.Children[0].Type) {
		return corpusRead{}
	}
	content := blockTextContent(whole, false, "")
	held, err := heldByItsOneBlockOf(whole)
	if err != nil {
		return corpusRead{cut: true, err: err}
	}
	if content == "" {
		item, err := decodedTreeOf(held)
		if err != nil {
			return corpusRead{cut: true, err: err}
		}
		nothing, err := decodedTreeOf(blockHoldingNothing)
		if err != nil {
			return corpusRead{cut: true, err: err}
		}
		read := corpusRead{cut: true, count: corpusEmpty}
		if same, _ := sameNodes(item, nothing); !same {
			read.failure = fmt.Sprintf("\n%q\n\tcut to nothing\n\twant     %s", whole, held)
		}
		return read
	}
	got, err := treeContentOf(pmdoc.DisplayJSON(content, pmdoc.DisplayLatest))
	if err != nil {
		return corpusRead{cut: true, err: err}
	}
	read, err := decodedTreeOf(got)
	if err != nil {
		return corpusRead{cut: true, err: err}
	}
	item, err := decodedTreeOf(held)
	if err != nil {
		return corpusRead{cut: true, err: err}
	}
	if same, byRuns := sameNodes(read, item); same && byRuns {
		return corpusRead{cut: true, count: corpusByRuns}
	} else if same {
		return corpusRead{cut: true, count: corpusExact}
	}
	if alignSpanEnds(read, item) {
		if same, _ := sameNodes(read, item); same {
			return corpusRead{cut: true, count: corpusSpanEnds}
		}
	}
	read, err = decodedTreeOf(got)
	if err != nil {
		return corpusRead{cut: true, err: err}
	}
	if withoutBlankCodeEnd(item) {
		if same, _ := sameNodes(read, item); same {
			return corpusRead{cut: true, count: corpusSetAside}
		}
	}
	return corpusRead{cut: true, failure: fmt.Sprintf("\n%q\n\tcut %q\n\treads as %s\n\twant     %s", whole, content, got, held)}
}

type corpusCounts struct {
	texts, cut, empty, exact, byRuns, spanEnds, setAside int
}

var blockHoldingNothing = json.RawMessage(`[{"type":"paragraph"}]`)

func withoutBlankCodeEnd(item any) bool {
	nodes, _ := item.([]any)
	if len(nodes) == 0 {
		return false
	}
	last, _ := nodes[len(nodes)-1].(map[string]any)
	if last["type"] != "code_block" {
		return withoutBlankCodeEnd(last["content"])
	}
	texts, _ := last["content"].([]any)
	if len(texts) != 1 {
		return false
	}
	node, _ := texts[0].(map[string]any)
	text, _ := node["text"].(string)
	lines := strings.Split(text, "\n")
	kept := len(lines)
	for kept > 0 && strings.Trim(lines[kept-1], " \t") == "" {
		kept--
	}
	if kept == len(lines) {
		return false
	}
	if kept == 0 {
		delete(last, "content")
	} else {
		node["text"] = strings.Join(lines[:kept], "\n")
	}
	return true
}

func randomItemTexts(count int) []string {
	random := rand.New(rand.NewPCG(0x9e3779b97f4a7c15, 1))
	pick := func(from ...string) string { return from[random.IntN(len(from))] }
	texts := make([]string, 0, count)
	for range count {
		opener := strings.Repeat(" ", 1+random.IntN(3))
		var text strings.Builder
		text.WriteString(opener + ":::callout{}\n")
		for range 1 + random.IntN(5) {
			switch random.IntN(8) {
			case 0:
			case 1:
				for range 1 + random.IntN(3) {
					text.WriteString(pick(" ", "  ", "\t"))
				}
			default:
				if random.IntN(4) != 0 {
					text.WriteString(opener)
				}
				for range random.IntN(4) {
					text.WriteString(pick(" ", "  ", "\t"))
				}
				for range random.IntN(3) {
					text.WriteString(pick("-", "*", "+", "1.", "2)", ">"))
					text.WriteString(pick(" ", "  ", "\t", " \t", "\t\t"))
				}
				text.WriteString(pick("word", "***", "", "`"))
			}
			text.WriteByte('\n')
		}
		texts = append(texts, text.String()+opener+":::")
	}
	return texts
}

func openerLineFenceTexts() []string {
	var texts []string
	for _, opener := range []string{"", " ", "  ", "   ", "    ", "\t", " \t", "  \t"} {
		for _, line := range []string{"Para.", " Para.", "  Para.", "   Para.", "    Code.", "     Code.", "      Code.", "\tTab.", " \tTab.", "  \tTab.", "   \tTab.", "\t\tTwo tabs.", " \t\tCode.", "  \t\tCode.", "  \t\t\tCode3.", "   \t\t\tCode3."} {
			for _, fence := range []string{"", " ", "  ", "   ", "    ", "     ", "      ", "\t", " \t"} {
				texts = append(texts, opener+":::callout{}\n"+line+"\n"+fence+":::")
			}
		}
	}
	return texts
}

var tabAndContainerTexts = []string{
	"  :::callout{}\n  ```\n  \tcode\n  ```\n  :::",
	" :::callout{}\n ```\n \tcode\n ```\n :::",
	"   :::callout{}\n   ```\n   \tcode\n   ```\n   :::",
	"  :::callout{}\n  ```\n    \tcode\n  ```\n  :::",
	"  :::callout{}\n  ```\n\tcode\n  ```\n  :::",
	"  :::callout{}\n  -\tItem.\n\n    Second para.\n  :::",
	"  :::callout{}\n  -\tItem.\n\n      Second para.\n  :::",
	"  :::callout{}\n  -\tItem.\n\n     Second para.\n  :::",
	"  :::callout{}\n  - Item.\n\n    Second para.\n  :::",
	"  :::callout{}\n  1.\tItem.\n\n     Second para.\n  :::",
	"  :::callout{}\n  1.\tItem.\n\n    Second para.\n  :::",
	" :::callout{}\n -\tItem.\n\n   Second para.\n :::",
	" :::callout{}\n -\tItem.\n\n    Second para.\n :::",
	"   :::callout{}\n   -\tItem.\n\n     Second para.\n   :::",
	"  :::callout{}\n  -\t\tCodeInItem.\n  :::",
	"  :::callout{}\n  >\tQuote.\n  :::",
	"  :::callout{}\n  >\t\tQuoteCode.\n  :::",
	" :::callout{}\n >\t\tQuoteCode.\n :::",
	"  :::callout{}\n  > -\tItem.\n  :::",
	"  ::::callout{}\n  :::note{}\n  Inner.\n  :::\n  ::::",
	"  ::::callout{}\n    :::note{}\n    Inner.\n    :::\n  ::::",
	"  ::::callout{}\n  :::note{}\n  \tInnerTab.\n  :::\n  ::::",
	"  ::::callout{}\n   :::note{}\n   \tInnerTab.\n   :::\n  ::::",
	"  ::::callout{}\n  :::note{}\n      InnerCode.\n  :::\n  ::::",
	"  ::::callout{}\n      :::note{}\n  ::::",
	"  ::::callout{}\n     :::\n  ::::",
	"  ::::callout{}\n  :::callout{}\n  Inner.\n  :::\n  ::::",
	"  ::::callout{}\n    :::callout{}\n    Inner.\n    :::\n  ::::",
	"  ::::callout{}\n  :::callout{}\n  \tInnerTab.\n  :::\n  ::::",
	"  ::::callout{}\n   :::callout{}\n   \tInnerTab.\n   :::\n  ::::",
	"  ::::callout{}\n  :::callout{}\n      InnerCode.\n  :::\n  ::::",
	"  ::::callout{}\n  :::callout{}\n  ```\n  \tx\n  ```\n  :::\n  ::::",
	" ::::callout{}\n   :::callout{}\n   Inner.\n     :::\n ::::",
	"   ::::callout{}\n\t:::callout{}\n\tInner.\n\t:::\n   ::::",
	"  ::::callout{}\n  \t:::callout{}\n  \tInner.\n  \t:::\n  ::::",
	"  ::::callout{}\n      :::\n  ::::",
	"  :::callout{}\n     ::::\n  :::",
	"  :::callout{}\n\n  Para.\n\n  :::",
	"  :::callout{}\n  Para.\n   \n  Two.\n  :::",
	"  :::callout{}\n      a\n        \n      b\n  :::",
	"  :::callout{}\n      a\n  \t\t\n      b\n  :::",
	"  :::callout{}\n      a\n\t\n      b\n  :::",
	"  :::callout{}\n  ```\n  a\n     \n  b\n  ```\n  :::",
	"  :::callout{}\n  ```\n  a\n  \t\n  b\n  ```\n  :::",
	"  :::callout{}\r\n  CRLF.\r\n  :::",
	"  :::callout{}\r\n  Para.\r\n  :::\r",
	"  :::callout{}\n  - a\n  - b\n\n    more\n  :::",
	"  :::callout{}\n  - a\n    - b\n  :::",
	"  :::callout{}\n  - a\n\t- b\n  :::",
	"  :::callout{}\n  - a\n  \t- b\n  :::",
	"  :::callout{}\n    ```\n    x\n    ```\n  :::",
	"  :::callout{}\n   ```\n  x\n   ```\n  :::",
	"  :::callout{}\n  ~~~\n   x\n  ~~~\n  :::",
	"  :::callout{}\n  ```\n  :::\n  ```\n  :::",
	"  ::::callout{}\n  ```\n  :::\n  ```\n  ::::",
	"  ::::callout{}\n  ```\n     :::\n  ```\n  ::::",
	"  :::callout{}\n  a\tb\n  :::",
	"  :::callout{}\n      a\tb\n  :::",
	"  :::callout{}\n  | a\t| b |\n  |---|---|\n  :::",
	"  :::callout{}\n  Title\n  \t===\n  :::",
	"  :::callout{}\n  Title\n  ===\n  :::",
	"  :::callout{}\n  <div>\n  \tx\n  </div>\n  :::",
	"  :::callout{} \n  T.\n  :::",
	"  :::callout{title=\"x\"}\n  T.\n  :::",
	"   :::callout{}\n   > q\n lazy\n   :::",
	"  :::callout{}\n  para\n      lazy code?\n  :::",
}
