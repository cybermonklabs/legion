package issues

import (
	"context"

	legionops "github.com/sjawhar/envoy/dispatchops/legion"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// NoticeOperations binds the post of a daemon's notice to a handler that runs on the server that server
// answers.
func NoticeOperations(server func() *core.Server) []routing.Binding {
	answer := func(comment model.Comment, joinedThread string, advice *displaymodel.WriteAdvice) *legionops.NoticeAnswer {
		return &legionops.NoticeAnswer{Body: legionops.NoticeComment{
			ShapedComment: texttrees.NewShapedComment(comment, false), JoinedThread: joinedThread, Advice: advice,
		}}
	}
	post := func(ctx context.Context, in *legionops.NoticeRequest) (*legionops.NoticeAnswer, error) {
		s := &Server{Server: server()}
		caller, _, err := in.Callers().Admitted()
		if err != nil {
			return nil, err
		}
		notice := noticePost{issue: in.Issue, caller: caller.(model.Actor), input: in.Body, actor: func() (model.Actor, error) {
			writer, err := core.WriterOf(in.Callers(), in.Body.Actor)
			return writer.Actor, err
		}}
		stored, err := core.InWriteSchema(ctx, s.Server, func(ctx context.Context) (conversationkit.StoredComment, error) {
			return s.postNotice(ctx, notice, core.RecoveryHandle[core.CommentRecovery]{})
		})
		if err != nil {
			return nil, err
		}
		return answer(stored.Comment, stored.JoinedThread, stored.Advice), nil
	}
	repeat := func(ctx context.Context, request *routing.Request, point core.CommentRecovery) (*legionops.NoticeAnswer, error) {
		reader, _, err := request.Callers.Admitted()
		if err != nil {
			return nil, err
		}
		comment, err := conversationkit.Of(server()).ReplayedComment(ctx, reader.(model.Actor), point)
		if err != nil {
			return nil, err
		}
		return answer(comment, point.JoinedThread, nil), nil
	}
	return []routing.Binding{routing.Bind(legionops.PostNotice, post, routing.Hooks{
		Project: func(ctx context.Context, path routing.PathValues) (string, bool, error) {
			return core.IssueProject(ctx, server().Database(), path.PathValue("key"))
		},
		Recovery: routing.Recover(repeat, routing.ReplaysMerged),
	})}
}
