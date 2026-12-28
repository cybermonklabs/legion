package main

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

var mentionKinds = []string{
	"issue", "artifact", "ask", "comment", "message", "component", "block", "ask_block",
	"comment_block", "message_block",
}

func (p *seedPlan) buildMentionTargets() {
	for index, ask := range p.asks {
		if ask.Issue >= 0 {
			p.issueAsks = append(p.issueAsks, index)
		}
	}
	for index, comment := range p.comments {
		if comment.Issue >= 0 {
			p.issueComments = append(p.issueComments, index)
		}
	}
}

func (p *seedPlan) documentReference(index int) string {
	document := p.documents[index]
	if document.Primary {
		return "dispatch://" + p.issues[document.Issue].Key + "/spec"
	}
	if document.Issue >= 0 {
		return "dispatch://" + p.issues[document.Issue].Key + "/artifact/" + document.Slug
	}
	return "dispatch://" + p.projects[document.Project].Key + "/artifact/" + document.Slug
}

func (p *seedPlan) mentionText(kindIndex, nth int) string {
	kind := mentionKinds[kindIndex]
	if len(p.issueAsks) == 0 && (kind == "ask" || kind == "ask_block") ||
		len(p.issueComments) == 0 && (kind == "comment" || kind == "comment_block") {
		return p.documentReference(nth % len(p.documents))
	}
	switch kind {
	case "issue":
		return "dispatch://" + p.issues[nth%len(p.issues)].Key
	case "artifact":
		return p.documentReference(nth % len(p.documents))
	case "ask":
		ask := p.asks[p.issueAsks[nth%len(p.issueAsks)]]
		return "dispatch://" + p.issues[ask.Issue].Key + "/ask/" + ask.ID
	case "comment":
		comment := p.comments[p.issueComments[nth%len(p.issueComments)]]
		return "dispatch://" + p.issues[comment.Issue].Key + "/comment/" + comment.ID
	case "message":
		message := p.messages[nth%len(p.messages)]
		return "dispatch://" + p.issues[message.Issue].Key + "/message/" + message.ID
	case "component":
		component := p.components[nth%len(p.components)]
		return "dispatch://" + p.projects[component.Project].Key + "/component/" + component.ID
	case "block":
		return p.documentReference(nth%len(p.documents)) + "#b-" + text.EncodeBlockID(firstParagraphBlock)
	case "ask_block":
		ask := p.asks[p.issueAsks[nth%len(p.issueAsks)]]
		return "dispatch://" + p.issues[ask.Issue].Key + "/ask/" + ask.ID + "#b-" + askQuestionBlock
	case "comment_block":
		comment := p.comments[p.issueComments[nth%len(p.issueComments)]]
		return "dispatch://" + p.issues[comment.Issue].Key + "/comment/" + comment.ID + "#b-b1"
	default:
		message := p.messages[nth%len(p.messages)]
		return "dispatch://" + p.issues[message.Issue].Key + "/message/" + message.ID + "#b-b1"
	}
}

const firstParagraphBlock = "b2"

func (p *seedPlan) documentMarkdown(index, version int, random *rand.Rand, bytes int, indexed bool) string {
	document := p.documents[index]
	latest := version == document.Versions
	var builder strings.Builder
	builder.Grow(bytes + 512)
	builder.WriteString("# ")
	builder.WriteString(p.vocabulary.phrase(random, 5))
	builder.WriteString("\n\n")
	if !indexed {
		for paragraph := range paragraphsPerVersion {
			if paragraph > 0 {
				builder.WriteString("\n\n")
			}
			p.vocabulary.paragraph(&builder, random, bytes/paragraphsPerVersion)
		}
		builder.WriteString("\n")
		return builder.String()
	}
	var mentions []string
	if latest {
		mentions = p.documentMentions(index)
	}
	headMentions := len(mentions)
	if p.sizes.expertPress {
		headMentions = min(len(mentions), max(2, len(mentions)-document.Tail))
	}
	paragraphBytes := bytes / (paragraphsPerVersion + document.Tail)
	writeParagraph := func(citation int) {
		if citation < len(mentions) {
			builder.WriteString(mentions[citation])
			builder.WriteByte(' ')
		}
		p.vocabulary.paragraph(&builder, random, paragraphBytes)
	}
	for paragraph := range paragraphsPerVersion {
		if paragraph > 0 {
			builder.WriteString("\n\n")
		}
		if paragraph < headMentions {
			writeParagraph(paragraph)
		} else {
			writeParagraph(len(mentions))
		}
	}
	for range tablesPerVersion {
		builder.WriteString("\n\n| ")
		builder.WriteString(p.vocabulary.phrase(random, 2))
		builder.WriteString(" | ")
		builder.WriteString(p.vocabulary.phrase(random, 2))
		builder.WriteString(" |\n| --- | --- |\n| ")
		builder.WriteString(p.vocabulary.phrase(random, 3))
		builder.WriteString(" | ")
		builder.WriteString(p.vocabulary.phrase(random, 3))
		builder.WriteString(" |")
	}
	for paragraph := range document.Tail {
		builder.WriteString("\n\n")
		writeParagraph(headMentions + paragraph)
	}
	builder.WriteString("\n")
	return builder.String()
}

func (p *seedPlan) documentMentions(index int) []string {
	document := p.documents[index]
	if p.sizes.expertPress {
		return p.expertPressDocumentMentions(index)
	}
	if document.Chain >= 0 {
		return []string{
			p.documentReference(document.Chain),
			p.documentReference(document.Chain) + "#b-" + text.EncodeBlockID(firstParagraphBlock),
		}
	}
	if share(index, len(p.documents), p.sizes.DocumentMentions) == 0 {
		return nil
	}
	return []string{p.mentionText(index%len(mentionKinds), index)}
}

func (p *seedPlan) expertPressDocumentMentions(index int) []string {
	s := p.sizes
	distinct := share(index, s.Documents, s.DocumentMentions)
	repeats := share(index, s.Documents, s.DocumentBlockRefs-s.DocumentMentions)
	mentions := make([]string, 0, distinct+repeats)
	if chain := p.documents[index].Chain; chain >= 0 {
		target := p.documentReference(chain)
		mentions = append(mentions, target, refs.BlockRef(target, firstParagraphBlock))
	}
	if index == p.hub {
		for _, project := range p.expertPressPrivateProjects() {
			if project.Issues > 0 {
				mentions = append(mentions, "dispatch://"+p.issues[project.FirstIssue].Key)
			}
		}
	}
	for slot := 0; len(mentions) < distinct; slot++ {
		kind := (index + slot) % len(mentionKinds)
		target := p.mentionText(kind, index+1+slot/len(mentionKinds))
		if !slices.Contains(mentions, target) {
			mentions = append(mentions, target)
		}
	}
	for n := range repeats {
		mentions = append(mentions, mentions[n%distinct])
	}
	return mentions
}

func (p *seedPlan) itemBody(random *rand.Rand, blocks int, mention string, bytes int) string {
	var builder strings.Builder
	builder.Grow(bytes + 256)
	for block := range blocks {
		if block > 0 {
			builder.WriteString("\n\n")
		}
		if block == 0 && mention != "" {
			builder.WriteString(mention)
			builder.WriteByte(' ')
		}
		p.vocabulary.paragraph(&builder, random, bytes/blocks)
	}
	return builder.String()
}

func (p *seedPlan) askQuestion(random *rand.Rand, mention string, bytes int) string {
	var builder strings.Builder
	if mention != "" {
		builder.WriteString(mention)
		builder.WriteByte(' ')
	}
	p.vocabulary.paragraph(&builder, random, bytes)
	return builder.String()
}

func (p *seedPlan) askOptions(random *rand.Rand, count int) []model.AskOption {
	options := make([]model.AskOption, count)
	for index := range options {
		options[index].Label = p.vocabulary.phrase(random, 4)
		if index%2 == 0 {
			options[index].Description = p.vocabulary.phrase(random, 8)
		}
	}
	return options
}

func anchorJSON(documentID, blockID string, version int, quote string) string {
	return fmt.Sprintf(
		`{"artifact_id":%q,"block_id":%q,"mark_id":%q,"version":%d,"quote":%q,"orphaned":false}`,
		documentID, blockID, "mark-"+blockID+"-"+documentID[:8], version, quote)
}
