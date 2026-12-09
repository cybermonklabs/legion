package main

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// specMarkdown is the spec of the subject issue: `size` bytes of markdown, a heading, prose, and
// the question blocks blockIDs, the `specOf` of question-map-load.e2e.ts. The prose writes no `#`
// and no word shaped like an issue key, so the spec cites nothing. At 0 bytes it is the question
// blocks alone.
func specMarkdown(title string, size int, blockIDs []string) (string, error) {
	head := "# " + title + "\n\n"
	asks := make([]string, len(blockIDs))
	for index, id := range blockIDs {
		asks[index] = questionBlock(id, fmt.Sprintf("Which way does %s settle?", id))
	}
	tail := strings.Join(asks, "\n")
	if size == 0 {
		return tail, nil
	}
	room := size - len(head) - len(tail) - 2
	if room < 1 {
		return "", fmt.Errorf("spec_bytes is %d, too few for a heading and %d question blocks", size, len(blockIDs))
	}
	filler := strings.TrimRight(strings.Repeat(shapeSpecFiller, 3), " ")
	var prose strings.Builder
	for number := 1; prose.Len() < room; number++ {
		fmt.Fprintf(&prose, "Paragraph %d: %s\n\n", number, filler)
	}
	body := strings.TrimRight(prose.String()[:room], " \n")
	body += strings.Repeat(".", room-len(body))
	spec := head + body + "\n\n" + tail
	if len(spec) != size {
		return "", fmt.Errorf("the spec is %d bytes, not %d", len(spec), size)
	}
	return spec, nil
}

// questionBlock is the question block id of a spec, asking question with the two options Yes and
// No, as question-map-load.e2e.ts's specOf writes one.
func questionBlock(id, question string) string {
	return fmt.Sprintf(":::ask{#%s urgency=\"med\" multiple=\"false\"}\n%s\n\n- Yes\n- No\n:::\n", id, question)
}

// largestSpecMarkdown is the INFRA-1196-shaped issue's spec: each of its headings opens a part,
// and the parts share its plain paragraphs, its requirements (r1, r2, …), its decisions (d1, d2, …),
// its tables and its questions (the question blocks questions names, each a question that offers
// no option) as evenly as they can, in that order within a part; with no heading, those blocks
// stand alone.
//
// Its paragraphs are every paragraph block the document service reads in it (docs.Service.Blocks,
// which `include=blocks` and the census read): a requirement block holds its words as a paragraph,
// its content being `paragraph+`, and a question block holds its question as one, so paragraphs less
// requirements and questions are plain paragraphs, which validate holds to 0 or more. A decision
// holds its wording in a code block: its content is `block+`, so it adds no paragraph, heading or
// table to the counts, even at ci's paragraph floor. A heading and a table add no paragraph block,
// a table being one block however many rows and cells it holds. The text writes no `#` and no word
// shaped like an issue key, so the spec cites nothing.
func largestSpecMarkdown(counts LargestIssueCounts, questions []string) string {
	var blocks []string
	parts := counts.Headings
	plain := counts.Paragraphs - counts.Requirements - counts.Questions
	requirement, decision, paragraph, table, question := 0, 0, 0, 0, 0
	for part := range max(parts, 1) {
		if parts > 0 {
			blocks = append(blocks, fmt.Sprintf("## Part %d\n", part+1))
		}
		inPart := func(total int) int {
			if parts == 0 {
				return total
			}
			return share(part, parts, total)
		}
		for range inPart(plain) {
			paragraph++
			blocks = append(blocks, fmt.Sprintf("Paragraph %d: %s\n", paragraph, strings.TrimRight(shapeSpecFiller, " ")))
		}
		for range inPart(counts.Requirements) {
			requirement++
			blocks = append(blocks, fmt.Sprintf(":::requirement{#r%d}\nRequirement %d: the reader sees the page within its bound.\n:::\n", requirement, requirement))
		}
		for range inPart(counts.Decisions) {
			decision++
			blocks = append(blocks, fmt.Sprintf(":::decision{#d%d}\n```\nDecision %d: the ledger keeps its own clock; the mirror reads it.\n```\n:::\n", decision, decision))
		}
		for range inPart(counts.Tables) {
			table++
			blocks = append(blocks, fmt.Sprintf("| Table %d | Value |\n| --- | --- |\n| ledger | mirror |\n", table))
		}
		for range inPart(counts.Questions) {
			blocks = append(blocks, fmt.Sprintf(":::ask{#%s urgency=\"med\" multiple=\"false\"}\nWhich way does question %d settle?\n:::\n",
				questions[question], question+1))
			question++
		}
	}
	return strings.Join(blocks, "\n")
}

// largestCheckServes is how many requirements check n (from 0) of the INFRA-1196-shaped issue
// serves: one to seven, in turn, and never more than the spec holds.
func largestCheckServes(n, requirements int) int {
	return min(1+n%7, requirements)
}

// largestVerificationMarkdown is the INFRA-1196-shaped issue's Verification document: its checks
// (c1, c2, …), check n serving largestCheckServes of the spec's requirements from requirement n
// on, in turn.
func largestVerificationMarkdown(key string, counts LargestIssueCounts) string {
	blocks := make([]string, counts.Checks)
	for index := range blocks {
		serves := make([]string, largestCheckServes(index, counts.Requirements))
		for at := range serves {
			serves[at] = fmt.Sprintf("dispatch://%s/spec#b-%s", key, text.EncodeBlockID(fmt.Sprintf("r%d", (index+at)%counts.Requirements+1)))
		}
		blocks[index] = fmt.Sprintf(":::check{#c%d serves=%q surface=\"cli\" run=\"go test ./cmd/dispatch-seed\"}\nCheck %d holds at the shape's counts.\n:::\n",
			index+1, strings.Join(serves, " "), index+1)
	}
	return strings.Join(blocks, "\n")
}

// largestPlanMarkdown is the INFRA-1196-shaped issue's plan: its plan tasks (t1, t2, …).
func largestPlanMarkdown(counts LargestIssueCounts) string {
	blocks := make([]string, counts.PlanTasks)
	for index := range blocks {
		blocks[index] = fmt.Sprintf(":::plan_task{#t%d steps=\"implementer reviewer\"}\nTask %d: write the part.\n:::\n", index+1, index+1)
	}
	return strings.Join(blocks, "\n")
}

// copyDocumentName is the name of document number (from 0) of a copy, the role it plays and
// whether it is the copy's spec: its spec, its Verification document and its plan, as many as it
// holds, in that order, then the records scale-seed.ts names `record-NN.md`.
func copyDocumentName(number int) (string, string, bool) {
	switch number {
	case 0:
		return "spec.md", "", true
	case 1:
		return "verification.md", model.ArtifactRoleVerification, false
	case 2:
		return "plan.md", model.ArtifactRolePlan, false
	}
	return fmt.Sprintf("record-%02d.md", number-2), "", false
}

// copyDocumentMarkdown is document number of a copy holding blocks blocks, each a one-sentence
// paragraph, as scale-seed.ts's generatedDocument writes one; with no block it is empty.
func copyDocumentMarkdown(number, blocks int) string {
	return copyDocumentParagraphs(number, 0, blocks)
}

// copyDocumentParagraphs is the paragraphs from to to (counted from 0, to excluded) of document
// number of a copy, as copyDocumentMarkdown writes them: the markdown of copyDocumentMarkdown with
// from 0, and the rest of a longer document's from from on, which a document grown past the
// new-document limit adds (growLiveDocument). With no paragraph it is empty.
func copyDocumentParagraphs(number, from, to int) string {
	if to <= from {
		return ""
	}
	paragraphs := make([]string, 0, to-from)
	for index := from; index < to; index++ {
		paragraphs = append(paragraphs, fmt.Sprintf("Paragraph %d of record %d of the copy.", index+1, number))
	}
	return strings.Join(paragraphs, "\n\n") + "\n"
}

// shapeCommentBody is the body of comment `index` of `total`, `candidates` of which hold a `#`
// candidate, and whether this one does: the `commentBody` of question-map-load.e2e.ts. The
// candidates alternate between a question block of A's spec and an issue number, which names
// nothing.
func shapeCommentBody(total, candidates int, blockIDs []string, index int) (string, bool) {
	before, through := index*candidates/total, (index+1)*candidates/total
	switch {
	case through == before:
		return fmt.Sprintf("Note %d: the ledger and the mirror agree on this one.", index), false
	case before%2 == 0 && len(blockIDs) > 0:
		return fmt.Sprintf("Note %d: see #%s for the decision.", index, blockIDs[before/2%len(blockIDs)]), true
	default:
		return fmt.Sprintf("Note %d: the fix landed in #%d.", index, 6224+before), true
	}
}
