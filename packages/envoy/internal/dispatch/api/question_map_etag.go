package api

import (
	"context"
	"crypto/aes"
	"crypto/cipher"

	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const QuestionMapETagKeyInfo = "dispatch question-map etag v1"

const (
	questionMapETagMaxList = 8
	questionMapRoute       = "/api/v1/references/questions"
)

func newQuestionMapETagSeal(keys [][]byte) core.QuestionMapETagSeal {
	var seal core.QuestionMapETagSeal
	for _, key := range keys {
		block, err := aes.NewCipher(key)
		if err != nil {
			panic(fmt.Sprintf("dispatch: question-map ETag cipher: %v", err))
		}
		aead, err := cipher.NewGCMWithRandomNonce(block)
		if err != nil {
			panic(fmt.Sprintf("dispatch: question-map ETag AEAD: %v", err))
		}
		seal.Aeads = append(seal.Aeads, aead)
	}
	return seal
}

type questionMapValidator struct {
	sealed *core.QuestionMapTagState
	ofBody bool
	sight  string
}

func (s *server) questionMapAAD(trees bool, kind, canonicalID string, who model.Actor, sight string) []byte {
	cred, _ := graphstore.ActingCredentialBytes(who)
	aad := fmt.Appendf(nil,
		"trees=%t\nparser=%d\nbuild=%q\nroute=%q\nkind=%q\nid=%q\ncred=%q\n",
		trees, pmdoc.DisplayTreeVersionNow(), s.Deps.BuildCommit,
		questionMapRoute, kind, canonicalID, string(cred),
	)
	if sight != "" {
		aad = fmt.Appendf(aad, "sight=%q\n", sight)
	}
	return aad
}

func parseQuestionMapIfNoneMatch(headerValues []string) []string {
	var elements []string
	for _, line := range headerValues {
		elements = appendIfNoneMatchElements(elements, line)
		if len(elements) > questionMapETagMaxList {
			return nil
		}
	}
	var opaques []string
	for _, elem := range elements {
		if elem == "*" {
			continue
		}
		trimmed := strings.TrimPrefix(elem, "W/")
		if len(trimmed) < 2 || trimmed[0] != '"' || trimmed[len(trimmed)-1] != '"' {
			continue
		}
		opaque := trimmed[1 : len(trimmed)-1]
		if !strings.HasPrefix(opaque, core.QuestionMapETagPrefix) {
			continue
		}
		opaques = append(opaques, opaque)
	}
	return opaques
}

func appendIfNoneMatchElements(dst []string, line string) []string {
	start := 0
	inQuote := false
	for i := 0; i <= len(line); i++ {
		if i < len(line) {
			switch line[i] {
			case '"':
				inQuote = !inQuote
				continue
			case ',':
				if inQuote {
					continue
				}
			default:
				continue
			}
		}
		elem := strings.TrimSpace(line[start:i])
		start = i + 1
		if elem == "" {
			continue
		}
		dst = append(dst, elem)
		if len(dst) > questionMapETagMaxList {
			return dst
		}
	}
	return dst
}

type openedQuestionMapCandidate struct {
	quoted string
	state  core.QuestionMapTagState
}

func (s *server) checkQuestionMapNotModified(ctx context.Context, aad []byte, ifNoneMatch []string) (string, bool, error) {
	if !s.QuestionMapSeal.Ready() || len(ifNoneMatch) == 0 {
		return "", false, nil
	}
	opaques := parseQuestionMapIfNoneMatch(ifNoneMatch)
	if len(opaques) == 0 {
		return "", false, nil
	}
	candidates := make([]openedQuestionMapCandidate, 0, len(opaques))
	for _, opaque := range opaques {
		state, err := s.QuestionMapSeal.OpenOpaque(aad, opaque)
		if err != nil {
			continue
		}
		candidates = append(candidates, openedQuestionMapCandidate{
			quoted: `"` + opaque + `"`,
			state:  state,
		})
	}
	if len(candidates) == 0 {
		return "", false, nil
	}

	docSet := map[string]struct{}{}
	ownerIssueSet := map[string]struct{}{}
	ownerArtifactSet := map[string]struct{}{}
	projectSet := map[string]struct{}{}
	for _, c := range candidates {
		if c.state.DocID != "" {
			docSet[c.state.DocID] = struct{}{}
		}
		for _, cd := range c.state.CopyDocs {
			if cd.ID != "" {
				docSet[cd.ID] = struct{}{}
			}
		}
		if c.state.OwnerIssueKey != "" {
			ownerIssueSet[c.state.OwnerIssueKey] = struct{}{}
		}
		if c.state.OwnerArtifactID != "" {
			ownerArtifactSet[c.state.OwnerArtifactID] = struct{}{}
		}
		if c.state.ProjectKey != "" {
			projectSet[c.state.ProjectKey] = struct{}{}
		}
	}

	revisions, err := refs.ReadQuestionMapRevisions(ctx, s.Deps.Store.Pool, refs.QuestionMapRevisionKeys{
		Documents:      sortedMapKeys(docSet),
		OwnerIssues:    sortedMapKeys(ownerIssueSet),
		OwnerArtifacts: sortedMapKeys(ownerArtifactSet),
		Projects:       sortedMapKeys(projectSet),
	})
	if err != nil {
		return "", false, err
	}

	for _, c := range candidates {
		if !revisions.SeesEveryProject && !c.state.OwnQuestions {
			continue
		}
		if !candidateMatchesRevisions(c.state, revisions) {
			continue
		}
		if c.state.ProjectKey != "" {
			projects, err := s.RequestViewer(ctx)
			if err != nil {
				return "", false, err
			}
			if !projects.Reads(c.state.ProjectKey) {
				continue
			}
		}
		return c.quoted, true, nil
	}
	return "", false, nil
}

func sortedMapKeys(set map[string]struct{}) []string {
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func candidateMatchesRevisions(state core.QuestionMapTagState, revisions refs.QuestionMapRevisions) bool {
	if revisions.Documents[state.DocID] != state.DocRev {
		return false
	}
	if state.OwnerIssueKey != "" && revisions.OwnerIssues[state.OwnerIssueKey] != state.OwnerRev {
		return false
	}
	if state.OwnerArtifactID != "" && revisions.OwnerArtifacts[state.OwnerArtifactID] != state.OwnerRev {
		return false
	}
	if state.ProjectKey != "" && revisions.Projects[state.ProjectKey] != state.ProjectRev {
		return false
	}
	for _, cd := range state.CopyDocs {
		if revisions.Documents[cd.ID] != cd.Rev {
			return false
		}
	}
	return true
}

func copySourceDocsToTag(docs []refs.CopySourceDoc) []core.QuestionMapCopyDoc {
	if len(docs) == 0 {
		return nil
	}
	out := make([]core.QuestionMapCopyDoc, len(docs))
	for i, d := range docs {
		out[i] = core.QuestionMapCopyDoc{ID: d.ArtifactID, Rev: d.Rev}
	}
	return out
}
