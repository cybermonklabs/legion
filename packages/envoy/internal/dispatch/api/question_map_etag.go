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

// QuestionMapETagKeyInfo is the HKDF info string used to derive the AES-256-GCM keys that seal
// GET /api/v1/references/questions validators from DISPATCH_SIGNING_KEY.
const QuestionMapETagKeyInfo = "dispatch question-map etag v1"

const (
	questionMapETagPrefix  = "qm3."
	questionMapETagMaxList = 8
	questionMapRoute       = "/api/v1/references/questions"
	// questionMapOwnerIssuePrefix and questionMapOwnerArtifactPrefix open a sealed owner key: an
	// issue's key, or the id of a document that no issue owns (questionMapOwnerKey).
	questionMapOwnerIssuePrefix    = "i."
	questionMapOwnerArtifactPrefix = "a."
)

type questionMapCopyDoc struct {
	ID  string `json:"id"`
	Rev int64  `json:"r"`
}

// questionMapTagState is the plaintext sealed inside a question-map ETag: every key the map
// depends on together with its kept revision from the three question-map revision tables
// (question_document_revisions, question_owner_revisions, question_project_revisions), written
// whole and never a sum.
type questionMapTagState struct {
	DocID      string               `json:"d"`
	DocRev     int64                `json:"dr"`
	OwnerKey   string               `json:"o,omitempty"`
	OwnerRev   int64                `json:"or,omitempty"`
	ProjectKey string               `json:"p,omitempty"`
	ProjectRev int64                `json:"pr,omitempty"`
	CopyDocs   []questionMapCopyDoc `json:"c,omitempty"`
}

// questionMapETagSeal seals question-map validators under the first derived AES-256 key and opens
// them under any key of the set (key rotation), with AES-256-GCM and a random nonce per seal.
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
		return state, nil
	}
	return questionMapTagState{}, errors.New("question-map ETag does not open under any key for this request")
}

// questionMapAAD binds a sealed question-map ETag to the three lines listETag closes every list
// validator with (trees variant, display parser version, build commit), the route, the source's
// kind and canonical id, and the acting credential that the map's visibility rule reads.
func (s *server) questionMapAAD(trees bool, kind, canonicalID string, who model.Actor) []byte {
	var cred string
	if raw := graphstore.ActingCredential(who); raw != nil {
		if encoded, ok := raw.([]byte); ok {
			cred = string(encoded)
		} else {
			cred = fmt.Sprint(raw)
		}
	}
	return fmt.Appendf(nil,
		"trees=%t\nparser=%d\nbuild=%q\nroute=%q\nkind=%q\nid=%q\ncred=%q\n",
		trees, pmdoc.DisplayTreeVersionNow(), s.deps.BuildCommit,
		questionMapRoute, kind, canonicalID, cred,
	)
}

// parseQuestionMapIfNoneMatch parses RFC 9110 §13.1.2 If-None-Match header values into candidate
// opaque entity tags (weak W/ prefix stripped, quotes stripped, qm3. prefix required). A list with
// more than questionMapETagMaxList (8) non-empty elements skips 304 and reads the map; `*` is read
// as no field.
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

// appendIfNoneMatchElements splits a single If-None-Match header value on commas outside double
// quotes, appending trimmed non-empty elements to dst and stopping early past questionMapETagMaxList.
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

// checkQuestionMapNotModified checks If-None-Match candidates against the three question-map
// revision tables in a single SQL statement. It returns the matched quoted ETag and true when any
// opened candidate's sealed revisions all equal the database's current revisions (missing key = 0).
func (s *server) checkQuestionMapNotModified(ctx context.Context, aad []byte, ifNoneMatch []string) (string, bool, error) {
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
		if issueKey, ok := strings.CutPrefix(c.state.OwnerKey, questionMapOwnerIssuePrefix); ok && issueKey != "" {
			ownerIssueSet[issueKey] = struct{}{}
		} else if artID, ok := strings.CutPrefix(c.state.OwnerKey, questionMapOwnerArtifactPrefix); ok && artID != "" {
			ownerArtifactSet[artID] = struct{}{}
		}
		if c.state.ProjectKey != "" {
			projectSet[c.state.ProjectKey] = struct{}{}
		}
	}

	docIDs := sortedMapKeys(docSet)
	ownerIssues := sortedMapKeys(ownerIssueSet)
	ownerArtifacts := sortedMapKeys(ownerArtifactSet)
	projectKeys := sortedMapKeys(projectSet)

	docRevs, ownerIssueRevs, ownerArtifactRevs, projectRevs, err := readQuestionMapRevisions(
		ctx, s.deps.Store.Pool, docIDs, ownerIssues, ownerArtifacts, projectKeys,
	)
	if err != nil {
		return "", false, err
	}

	for _, c := range candidates {
		if candidateMatchesRevisions(c.state, docRevs, ownerIssueRevs, ownerArtifactRevs, projectRevs) {
			return c.quoted, true, nil
		}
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

func readQuestionMapRevisions(
	ctx context.Context,
	pool *store.Pool,
	docIDs, ownerIssues, ownerArtifacts, projectKeys []string,
) (docRevs, ownerIssueRevs, ownerArtifactRevs, projectRevs map[string]int64, err error) {
	rows, err := pool.Query(ctx, `
		select 'd'::text as kind, r.artifact_id::text as key, coalesce(sum(r.weight), 0)::bigint as rev
		from question_document_revisions r
		where r.artifact_id = any($1::uuid[])
		group by r.artifact_id
		union all
		select 'oi'::text, r.issue_key, coalesce(sum(r.weight), 0)::bigint
		from question_owner_revisions r
		where r.issue_key = any($2::text[]) and r.issue_key is not null
		group by r.issue_key
		union all
		select 'oa'::text, r.artifact_id::text, coalesce(sum(r.weight), 0)::bigint
		from question_owner_revisions r
		where r.artifact_id = any($3::uuid[]) and r.artifact_id is not null
		group by r.artifact_id
		union all
		select 'p'::text, r.project_key, coalesce(sum(r.weight), 0)::bigint
		from question_project_revisions r
		where r.project_key = any($4::text[])
		group by r.project_key
	`, docIDs, ownerIssues, ownerArtifacts, projectKeys)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("read question-map revisions: %w", err)
	}
	defer rows.Close()

	docRevs = map[string]int64{}
	ownerIssueRevs = map[string]int64{}
	ownerArtifactRevs = map[string]int64{}
	projectRevs = map[string]int64{}
	for rows.Next() {
		var kind, key string
		var rev int64
		if err := rows.Scan(&kind, &key, &rev); err != nil {
			return nil, nil, nil, nil, fmt.Errorf("scan question-map revision: %w", err)
		}
		switch kind {
		case "d":
			docRevs[key] = rev
		case "oi":
			ownerIssueRevs[key] = rev
		case "oa":
			ownerArtifactRevs[key] = rev
		case "p":
			projectRevs[key] = rev
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, nil, nil, fmt.Errorf("read question-map revisions: %w", err)
	}
	return docRevs, ownerIssueRevs, ownerArtifactRevs, projectRevs, nil
}

func candidateMatchesRevisions(state questionMapTagState, docRevs, ownerIssueRevs, ownerArtifactRevs, projectRevs map[string]int64) bool {
	if docRevs[state.DocID] != state.DocRev {
		return false
	}
	if state.OwnerKey != "" {
		if issueKey, ok := strings.CutPrefix(state.OwnerKey, questionMapOwnerIssuePrefix); ok {
			if ownerIssueRevs[issueKey] != state.OwnerRev {
				return false
			}
		} else if artID, ok := strings.CutPrefix(state.OwnerKey, questionMapOwnerArtifactPrefix); ok {
			if ownerArtifactRevs[artID] != state.OwnerRev {
				return false
			}
		} else {
			return false
		}
	}
	if state.ProjectKey != "" && projectRevs[state.ProjectKey] != state.ProjectRev {
		return false
	}
	for _, cd := range state.CopyDocs {
		if docRevs[cd.ID] != cd.Rev {
			return false
		}
	}
	return true
}

func questionMapOwnerKey(issueKey, artifactID string) string {
	if issueKey != "" {
		return questionMapOwnerIssuePrefix + issueKey
	}
	if artifactID != "" {
		return questionMapOwnerArtifactPrefix + artifactID
	}
	return ""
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

// questionMapReadHooks holds test-only synchronization callbacks inside readQuestionMapWithTag.
type questionMapReadHooks struct {
	afterScope         func()
	beforeCopy         func()
	beforeCopySnapshot func()
}
