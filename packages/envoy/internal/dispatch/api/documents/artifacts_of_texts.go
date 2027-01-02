package documents

import (
	"context"
	"fmt"
	"runtime/debug"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/artifacts"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/poolguard"
)

// textReadsAtOnce is the most connections that one list of the documents of texts holds at once.
const textReadsAtOnce = 6

func (s *Server) artifactsOfTexts(ctx context.Context, in *artifacts.ListInput, page keyset.Page, filters artifactFilters, questions bool) (*artifacts.ListOutput, error) {
	texts, err := textsNamed(in.Sources)
	if err != nil {
		return nil, err
	}
	admitted, _, err := in.Callers().Admitted()
	if err != nil {
		return nil, err
	}
	caller := admitted.(model.Actor)
	documentOf, err := s.documentsOfTexts(ctx, caller, texts)
	if err != nil {
		return nil, err
	}
	read, err := s.readDocumentsOfTexts(ctx, caller, documentOf, questions)
	if err != nil {
		return nil, err
	}
	seen, deleted := read.seen()
	if !filters.includeDeleted {
		seen = slices.DeleteFunc(seen, func(artifact model.Artifact) bool { return artifact.DeletedAt != nil })
	}
	listed := make(map[string]bool, len(seen))
	for _, artifact := range seen {
		listed[artifact.ID] = true
	}
	body := artifacts.ListedArtifacts{
		List: dispatchwire.List[artifacts.ListedArtifact]{Total: len(seen)}, Sources: make([]artifacts.TextDocument, len(texts)),
	}
	for index, text := range texts {
		answer := &body.Sources[index]
		answer.Source = in.Sources[index]
		switch document := documentOf[text]; {
		case listed[document]:
			answer.Artifact = &document
		case deleted[document]:
			answer.Code = apicode.ArtifactDeleted.Name()
		default:
			answer.Code = apicode.ArtifactNotFound.Name()
		}
	}
	rows, next := keyset.Sort(page, seen, placeOfArtifact)
	if len(rows) > 0 {
		if ctx, _, err = core.WithSnapshotViewer(ctx, read.viewer); err != nil {
			return nil, err
		}
	}
	request, _ := routing.RequestOf(ctx)
	shown, err := documentkit.Of(s.Server).ArtifactRowsV2(ctx, request.Headers, rows, read.heads, ArtifactIncludeOf(in.Include), asof.ElementsOf("/items"))
	if err != nil {
		return nil, s.unreadArtifact(ctx, err)
	}
	body.Items, body.Next = listedArtifactsOf(shown), next
	if questions {
		for index := range body.Items {
			if item := &body.Items[index]; item.DeletedAt == nil {
				item.Questions = questionsInText(read.maps[item.ID])
			}
		}
	}
	return &artifacts.ListOutput{Body: body}, nil
}

func textsNamed(sources []string) ([]refs.TextSource, error) {
	if len(sources) > artifacts.SourcesMax {
		return nil, apiform.CountExceeded(apicode.CapExceeded, "source", len(sources), artifacts.SourcesMax)
	}
	texts := make([]refs.TextSource, len(sources))
	for index, source := range sources {
		kind, id, _ := strings.Cut(source, ":")
		parsed, err := uuid.Parse(id)
		if err != nil || !strings.EqualFold(parsed.String(), id) || !slices.Contains(refs.QuestionSourceKinds, kind) {
			return nil, core.InputErrorf("source", apicode.InvalidInput, "source %q is not <kind>:<id>, the kind one of %s and the id a whole id",
				source, strings.Join(refs.QuestionSourceKinds, ", "))
		}
		texts[index] = refs.TextSource{Kind: kind, ID: parsed.String()}
	}
	return texts, nil
}

func (s *Server) documentsOfTexts(ctx context.Context, caller model.Actor, texts []refs.TextSource) (map[refs.TextSource]string, error) {
	s.QuestionMapHooks.RunStep("documents")
	documentOf := make(map[refs.TextSource]string, len(texts))
	batch := &pgx.Batch{}
	if err := refs.QueueTextDocuments(ctx, batch, caller, texts, documentOf); err != nil {
		return nil, err
	}
	if batch.Len() > 0 {
		if err := s.StoreOf(ctx).Pool.SendBatch(ctx, batch).Close(); err != nil {
			return nil, fmt.Errorf("read the documents of the texts: %w", err)
		}
	}
	s.QuestionMapHooks.RunStep("documents read")
	return documentOf, nil
}

// documentsOfTextsRead is the documents that the rows' snapshot shows the caller, and with questions the
// map of each in a snapshot of its own.
type documentsOfTextsRead struct {
	artifactListRead
	viewer    model.Viewer
	questions bool
	maps      map[string]refs.QuestionMapMeta
}

// seen is the documents that each snapshot that read them shows the caller, and those of them that one
// snapshot holds as deleted.
func (read documentsOfTextsRead) seen() (seen []model.Artifact, deleted map[string]bool) {
	deleted = map[string]bool{}
	for _, artifact := range read.artifacts {
		if read.questions {
			found := read.maps[artifact.ID]
			if !found.Stored || !found.Visible {
				continue
			}
			if artifact.DeletedAt == nil {
				artifact.DeletedAt, artifact.DeletedBy = found.DeletedAt, found.DeletedBy
			}
		}
		deleted[artifact.ID] = artifact.DeletedAt != nil
		seen = append(seen, artifact)
	}
	return seen, deleted
}

func (s *Server) readDocumentsOfTexts(ctx context.Context, caller model.Actor, documentOf map[refs.TextSource]string, questions bool) (documentsOfTextsRead, error) {
	read := documentsOfTextsRead{questions: questions, maps: make(map[string]refs.QuestionMapMeta, len(documentOf))}
	documents := make([]string, 0, len(documentOf))
	for _, document := range documentOf {
		documents = append(documents, document)
	}
	slices.Sort(documents)
	if documents = slices.Compact(documents); len(documents) == 0 {
		return read, nil
	}
	group, groupCtx := duty.NewGroup(ctx, textReadsAtOnce)
	beside := func(part func(context.Context) error) {
		group.Go(func() (err error) {
			defer func() {
				if recovered := recover(); recovered != nil {
					err = fmt.Errorf("a read of the documents of texts panicked: %v\n%s", recovered, debug.Stack())
				}
			}()
			readCtx, err := poolguard.ForConcurrentRead(groupCtx)
			if err != nil {
				return err
			}
			return part(readCtx)
		})
	}
	beside(func(ctx context.Context) (err error) {
		s.QuestionMapHooks.RunStep("rows")
		read.artifactListRead, read.viewer, err = s.rowsOfDocuments(ctx, caller, documents)
		s.QuestionMapHooks.RunStep("rows read")
		return err
	})
	maps := make([]refs.QuestionMapMeta, len(documents))
	if questions {
		for index, document := range documents {
			beside(func(ctx context.Context) (err error) {
				s.QuestionMapHooks.RunStep("maps")
				maps[index], err = s.questionsOfDocument(ctx, caller, document)
				s.QuestionMapHooks.RunStep("maps read")
				return err
			})
		}
	}
	if err := group.Wait(); err != nil {
		return documentsOfTextsRead{}, err
	}
	for index, document := range documents {
		read.maps[document] = maps[index]
	}
	return read, nil
}

// rowsOfDocuments reads the documents that caller may see, deleted ones too, with their heads and their
// approvals, in one snapshot.
func (s *Server) rowsOfDocuments(ctx context.Context, caller model.Actor, documents []string) (artifactListRead, model.Viewer, error) {
	credential, err := access.CredentialArgument(caller)
	if err != nil {
		return artifactListRead{}, model.Viewer{}, err
	}
	list := artifactsNamed(documents, artifactFilters{includeDeleted: true})
	sight := `with sight as materialized (select ` + access.ResolveArgumentSQL(list.Argument(credential)) + ` as arg)`
	list.KeepSeenBy("(select arg from sight)")
	read := artifactListRead{heads: make(map[string]documentkit.ArtifactHead, len(documents))}
	var argument []byte
	batch := &pgx.Batch{}
	batch.Queue(`select `+access.ResolveArgumentSQL("$1"), credential).QueryRow(func(row pgx.Row) error { return row.Scan(&argument) })
	batch.Queue(sight+list.selection(), list.arguments...).Query(func(rows pgx.Rows) (err error) {
		read.artifacts, err = documentkit.CollectArtifacts(rows)
		return err
	})
	approve := documentkit.QueueHeadsOf(ctx, batch, documents, read.heads)
	snapshot, err := s.StoreOf(ctx).Pool.ReadSnapshot(ctx, batch)
	if err != nil {
		return artifactListRead{}, model.Viewer{}, fmt.Errorf("read the documents of the texts: %w", err)
	}
	defer snapshot.Rollback(ctx)
	viewer, err := access.ArgumentViewer(argument)
	if err != nil {
		return artifactListRead{}, model.Viewer{}, err
	}
	access.KeepReader(ctx, viewer)
	if err := snapshot.Commit(ctx, &pgx.Batch{}); err != nil {
		return artifactListRead{}, model.Viewer{}, err
	}
	approve(documentkit.ArtifactPointers(read.artifacts))
	return read, viewer, nil
}

// questionsOfDocument reads the questions of document that caller may see. Where some of its blocks are
// copies of other questions, one snapshot holds the document and those questions.
func (s *Server) questionsOfDocument(ctx context.Context, caller model.Actor, document string) (refs.QuestionMapMeta, error) {
	var found refs.QuestionMapMeta
	var viewer model.Viewer
	judged := func() (*pgx.Batch, error) {
		batch := &pgx.Batch{}
		return batch, refs.QueueQuestionMapJudged(ctx, batch, caller, document, s.QuestionBlocksCache, &found, &viewer)
	}
	batch, err := judged()
	if err != nil {
		return found, err
	}
	pool := s.StoreOf(ctx).Pool
	if err := pool.SendBatch(ctx, batch).Close(); err != nil {
		return found, err
	}
	access.KeepReader(ctx, viewer)
	if !found.HasPendingCopies() {
		return found, nil
	}
	if batch, err = judged(); err != nil {
		return found, err
	}
	snapshot, err := pool.ReadSnapshot(ctx, batch)
	if err != nil {
		return found, err
	}
	defer snapshot.Rollback(ctx)
	access.KeepReader(ctx, viewer)
	s.QuestionMapHooks.RunBeforeCopy()
	copies := &pgx.Batch{}
	refs.QueueQuestionMapCopies(copies, viewer, caller.Recorded(), &found)
	return found, snapshot.Commit(ctx, copies)
}

func questionsInText(found refs.QuestionMapMeta) []artifacts.TextQuestion {
	inText := found.InText()
	questions := make([]artifacts.TextQuestion, len(inText))
	for index, question := range inText {
		questions[index] = artifacts.TextQuestion{BlockID: question.BlockID, Ask: question.Ask}
		if question.Reference != "" {
			questions[index].Reference = &question.Reference
		}
	}
	return questions
}
