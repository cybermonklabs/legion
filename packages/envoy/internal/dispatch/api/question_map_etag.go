package api

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const QuestionMapETagKeyInfo = "dispatch question-map etag v1"

const (
	questionMapETagPrefix  = "qm3."
	questionMapETagMaxList = 8
	questionMapRoute       = "/api/v1/references/questions"
)

type questionMapCopyDoc struct {
	ID  string `json:"id"`
	Rev int64  `json:"r"`
}

type questionMapTagState struct {
	DocID           string               `json:"d"`
	DocRev          int64                `json:"dr"`
	OwnerIssueKey   string               `json:"oi,omitempty"`
	OwnerArtifactID string               `json:"oa,omitempty"`
	OwnerRev        int64                `json:"or,omitempty"`
	ProjectKey      string               `json:"p,omitempty"`
	ProjectRev      int64                `json:"pr,omitempty"`
	CopyDocs        []questionMapCopyDoc `json:"c,omitempty"`
	SourceKind      string               `json:"sk,omitempty"`
	SourceID        string               `json:"si,omitempty"`
	SourceAccess    string               `json:"sa,omitempty"`
	SourceViewer    string               `json:"sv,omitempty"`
}

type questionMapETagSeal struct {
	aeads []cipher.AEAD
}

func newQuestionMapETagSeal(keys [][]byte) questionMapETagSeal {
	var seal questionMapETagSeal
	for _, key := range keys {
		block, err := aes.NewCipher(key)
		if err != nil {
			panic(fmt.Sprintf("dispatch: question-map ETag cipher: %v", err))
		}
		aead, err := cipher.NewGCMWithRandomNonce(block)
		if err != nil {
			panic(fmt.Sprintf("dispatch: question-map ETag AEAD: %v", err))
		}
		seal.aeads = append(seal.aeads, aead)
	}
	return seal
}

func (s questionMapETagSeal) ready() bool {
	return len(s.aeads) > 0
}

func (s questionMapETagSeal) seal(aad []byte, state questionMapTagState) (string, error) {
	if !s.ready() {
		return "", errors.New("question-map ETag seal has no key")
	}
	plain, err := json.Marshal(state)
	if err != nil {
		return "", err
	}
	ciphertext := s.aeads[0].Seal(nil, nil, plain, aad)
	return `"` + questionMapETagPrefix + base64.RawURLEncoding.EncodeToString(ciphertext) + `"`, nil
}

func (s questionMapETagSeal) openOpaque(aad []byte, opaque string) (questionMapTagState, error) {
	if !s.ready() {
		return questionMapTagState{}, errors.New("question-map ETag seal has no key")
	}
	encoded, ok := strings.CutPrefix(opaque, questionMapETagPrefix)
	if !ok {
		return questionMapTagState{}, fmt.Errorf("question-map ETag does not carry prefix %q", questionMapETagPrefix)
	}
	ciphertext, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return questionMapTagState{}, errors.New("question-map ETag is not base64url")
	}
	for _, aead := range s.aeads {
		plain, err := aead.Open(nil, nil, ciphertext, aad)
		if err != nil {
			continue
		}
		var state questionMapTagState
		if err := json.Unmarshal(plain, &state); err != nil {
			return questionMapTagState{}, errors.New("question-map ETag payload is malformed")
		}
		if state.OwnerIssueKey != "" && state.OwnerArtifactID != "" {
			return questionMapTagState{}, errors.New("question-map ETag names two owners")
		}
		return state, nil
	}
	return questionMapTagState{}, errors.New("question-map ETag does not open under any key for this request")
}

func (s *server) questionMapAAD(trees bool, kind, canonicalID string, who model.Actor) []byte {
	cred, _ := graphstore.ActingCredential(who).([]byte)
	return fmt.Appendf(nil,
		"trees=%t\nparser=%d\nbuild=%q\nroute=%q\nkind=%q\nid=%q\ncred=%q\n",
		trees, pmdoc.DisplayTreeVersionNow(), s.deps.BuildCommit,
		questionMapRoute, kind, canonicalID, string(cred),
	)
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
		if !strings.HasPrefix(opaque, questionMapETagPrefix) {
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
	state  questionMapTagState
}

func (s *server) checkQuestionMapNotModified(ctx context.Context, aad []byte, ifNoneMatch []string, kind, id string) (string, bool, error) {
	if !s.questionMapSeal.ready() || len(ifNoneMatch) == 0 {
		return "", false, nil
	}
	opaques := parseQuestionMapIfNoneMatch(ifNoneMatch)
	if len(opaques) == 0 {
		return "", false, nil
	}
	candidates := make([]openedQuestionMapCandidate, 0, len(opaques))
	for _, opaque := range opaques {
		state, err := s.questionMapSeal.openOpaque(aad, opaque)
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

	argument, err := cacheViewerArgument(ctx)
	if err != nil {
		return "", false, err
	}
	author := refs.VisibilityArg(cacheAuthor(ctx).Recorded())
	viewer := cacheViewerValue
	statement := scopeCacheReadWith("$7", "$8") + `, revisions as materialized (` + refs.QuestionMapRevisionStatement() + `)
		select coalesce((select jsonb_agg(jsonb_build_object('kind',kind,'key',key,'rev',rev)) from revisions),'[]'::jsonb),
			` + viewer + `, case when $5::text='artifact' then '' else ` + questionSourceEvidenceSQL("$5", "$6") + ` end,
			case when $5::text='artifact' then true else ` + store.ScopeCacheReadySQL + ` end`
	var encoded, rawViewer []byte
	var currentEvidence string
	var stored bool
	if err := s.scopeCacheQueryer(ctx).QueryRow(ctx, statement, sortedMapKeys(docSet), sortedMapKeys(ownerIssueSet),
		sortedMapKeys(ownerArtifactSet), sortedMapKeys(projectSet), kind, id, argument, author).Scan(&encoded, &rawViewer, &currentEvidence, &stored); err != nil {
		return "", false, err
	}
	var rows []struct {
		Kind, Key string
		Rev       int64
	}
	if err := json.Unmarshal(encoded, &rows); err != nil {
		return "", false, err
	}
	revisions := refs.QuestionMapRevisions{Documents: map[string]int64{}, OwnerIssues: map[string]int64{},
		OwnerArtifacts: map[string]int64{}, Projects: map[string]int64{}}
	for _, row := range rows {
		switch row.Kind {
		case "d":
			revisions.Documents[row.Key] = row.Rev
		case "oi":
			revisions.OwnerIssues[row.Key] = row.Rev
		case "oa":
			revisions.OwnerArtifacts[row.Key] = row.Rev
		case "p":
			revisions.Projects[row.Key] = row.Rev
		}
	}
	validation, normalizedViewer, err := normalizedCacheViewer(ctx, rawViewer)
	if err != nil {
		return "", false, err
	}
	projects, _ := viewerFrom(validation)

	for _, c := range candidates {
		if kind != "artifact" && (c.state.SourceKind != kind || c.state.SourceID != id || c.state.SourceAccess == "") {
			continue
		}
		if c.state.SourceKind != "" && (!stored || currentEvidence != c.state.SourceAccess || normalizedViewer != c.state.SourceViewer) {
			continue
		}
		if !candidateMatchesRevisions(c.state, revisions) {
			continue
		}
		if c.state.ProjectKey != "" && !viewerReads(projects, c.state.ProjectKey) {
			continue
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

func candidateMatchesRevisions(state questionMapTagState, revisions refs.QuestionMapRevisions) bool {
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

func copySourceDocsToTag(docs []refs.CopySourceDoc) []questionMapCopyDoc {
	if len(docs) == 0 {
		return nil
	}
	out := make([]questionMapCopyDoc, len(docs))
	for i, d := range docs {
		out[i] = questionMapCopyDoc{ID: d.ArtifactID, Rev: d.Rev}
	}
	return out
}

type questionMapReadHooks struct {
	afterScope         func()
	beforeCopy         func()
	beforeCopySnapshot func()
}
