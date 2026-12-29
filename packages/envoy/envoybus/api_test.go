package envoybus_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestThePackageHandsOutNoRawHandle(t *testing.T) {
	names, leaks := readRoomAPI(t, ".")
	require.Empty(t, leaks, "public API mentions raw types")
	want := []string{
		"BucketMissing", "ConnectPrivateProjects", "ConnectRoleService", "ConnectRooms", "ConnectsAsStaticUser", "DispatchPostEventID", "ErrClosed", "ErrLostWithConnection", "ErrNoDeadline", "ErrNoResponders", "ErrNobodyListens", "ErrNotRoleServiceEndpoint", "ErrNotRoomSubject", "ErrReconnecting", "ErrRefused", "ErrRepliesDropped", "ErrTooLarge", "KeptAttemptMsgID",
		"ConnectDispatchSessions", "ConnectPublisher",
		"DispatchSessions", "DispatchSessions.AwaitReplies", "DispatchSessions.CheckPresence", "DispatchSessions.Close", "DispatchSessions.EverySession", "DispatchSessions.Follows", "DispatchSessions.Present", "DispatchSessions.PresenceState", "DispatchSessions.PresenceWasConfirmed", "DispatchSessions.Read", "DispatchSessions.ReplyState", "DispatchSessions.Resolve", "DispatchSessions.Roles", "DispatchSessions.Successors", "DispatchSessions.Unfollow", "DispatchSessions.WasConfirmed",
		"DirectSendAttempt", "DirectSendAttempt.Attempt", "DirectSendAttempt.Message", "DirectSendAttempt.Session",
		"DirectSendPublication", "DirectSendPublication.Epoch", "DirectSendPublication.EventID", "DirectSendPublication.StreamID",
		"ErrBadRequest", "ErrBadRequest.Error", "ErrBadRequest.Words",
		"ErrMayHaveActed", "ErrMayHaveActed.Err", "ErrMayHaveActed.Error", "ErrMayHaveActed.Unwrap",
		"ErrUnavailable", "ErrUnavailable.Err", "ErrUnavailable.Error", "ErrUnavailable.Reason", "ErrUnavailable.RetryAfter", "ErrUnavailable.Unwrap",
		"ErrNoPublicationID", "ErrWindowDeadline", "ErrNotAcknowledged", "ErrPublishUnconfirmed", "ErrPublishDenied", "ErrPublicationRefused", "ErrNotCaptured", "ErrStreamFull", "ErrUnacknowledged",
		"Publisher", "Publisher.Close", "Publisher.PublishDirectSend", "Publisher.PublishStoredAck", "Publisher.RecordDirectSendOrigin",
		"PublisherClocks", "PublisherClocks.Acknowledgement", "PublisherClocks.KeepPeriod", "PublisherClocks.Window",
		"StoredAck", "StoredAck.Duplicate", "StoredAck.Resent", "StoredAck.Sequence",
		"PrivateProjects", "PrivateProjects.AwaitConnected", "PrivateProjects.Close", "PrivateProjects.Connected", "PrivateProjects.Sync",
		"PrivateProjectsSync", "PrivateProjectsSync.Compared", "PrivateProjectsSync.Deleted", "PrivateProjectsSync.Put", "PrivateProjectsSync.Unexplained",
		"ProjectPrivacy", "ProjectPrivacy.Explained", "ProjectPrivacy.Newest", "ProjectPrivacy.NewestState", "PublishDedupePrefix",
		"QueueBound", "QueueBound.Bytes", "QueueBound.Messages",
		"Replies", "Replies.Dropped", "Replies.Read",
		"RepliesConfirmed", "RepliesNotConnected", "RepliesPending", "RepliesRefused", "ReplyState",
		"RoleService", "RoleService.AwaitReplies", "RoleService.Close", "RoleService.MaxPayload", "RoleService.ReplyState", "RoleService.Request", "RoleService.WasConfirmed",
		"RoleServiceAnswer", "RoleServiceAnswer.Body", "RoleServiceAnswer.Headers", "RoleServiceAnswer.ReplySubject", "RoleServiceAnswer.Subject",
		"RoleServiceOption",
		"RoomDrops", "RoomDrops.Channel", "RoomDrops.Queue", "RoomDrops.Unverified",
		"RoomMessage", "RoomMessage.Data", "RoomMessage.Subject",
		"RoomPattern", "RoomRetained", "RoomRetained.ChannelMessages", "RoomRetained.QueueBytes", "RoomRetained.QueueMessages",
		"RoomSubject", "RoomSubjectPrefix", "RoomSubscription", "RoomSubscription.Close", "RoomSubscription.Done",
		"RoomSubscription.Dropped", "RoomSubscription.Lost", "RoomSubscription.PeakRetained", "RoomSubscription.Retained",
		"Rooms", "Rooms.Close", "Rooms.Connected", "Rooms.ConnectionChanged", "Rooms.MaxPayload", "Rooms.Publish", "Rooms.Reply", "Rooms.Request", "Rooms.Subscribe",
		"ServerRefusal", "UnexplainedProject", "UnexplainedProject.Project", "UnexplainedProject.Revision", "UnexplainedProject.State",
		"WithRoleServiceClock",
	}
	slices.Sort(want)
	require.Equal(t, want, names, "review any change to the public API")

	_, leaks = readRoomAPI(t, "testdata/rawapi")
	require.Equal(t, []string{"AliasLeak", "CallbackLeak", "EmbeddedLeak.Conn", "FieldLeak.Raw", "ParameterLeak", "ResultLeak"}, leaks)
}

func readRoomAPI(t *testing.T, dir string) (names, leaks []string) {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	require.NoError(t, err)
	require.NotEmpty(t, paths, "UNKNOWN: %s holds no Go file, so the check would read nothing", dir)
	for _, goFile := range paths {
		if strings.HasSuffix(goFile, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), goFile, nil, 0)
		require.NoError(t, err)
		imports := make(map[string]string, len(file.Imports))
		for _, spec := range file.Imports {
			importPath, err := strconv.Unquote(spec.Path.Value)
			require.NoError(t, err)
			alias := path.Base(importPath)
			if alias == "nats.go" {
				alias = "nats"
			}
			if spec.Name != nil {
				alias = spec.Name.Name
			}
			require.False(t, alias == "." && rawRoomImport(importPath), "cannot audit a dot import of %s", importPath)
			if dir == "." {
				require.False(t, strings.HasPrefix(importPath, "github.com/nats-io/"), "production import of %s", importPath)
			}
			imports[alias] = importPath
		}

		var visit func(string, ast.Expr)
		visit = func(name string, expr ast.Expr) {
			if expr == nil {
				return
			}
			leaked := false
			ast.Inspect(expr, func(node ast.Node) bool {
				switch node := node.(type) {
				case *ast.StructType:
					for _, field := range node.Fields.List {
						fields := field.Names
						if len(fields) == 0 {
							fields = []*ast.Ident{roomTypeName(field.Type)}
						}
						for _, id := range fields {
							if id != nil && id.IsExported() {
								member := name + "." + id.Name
								names = append(names, member)
								visit(member, field.Type)
							}
						}
					}
					return false
				case *ast.SelectorExpr:
					if alias, ok := node.X.(*ast.Ident); ok && rawRoomImport(imports[alias.Name]) {
						leaked = true
					}
				}
				return true
			})
			if leaked {
				leaks = append(leaks, name)
			}
		}

		for _, decl := range file.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				if !decl.Name.IsExported() {
					continue
				}
				name := decl.Name.Name
				if decl.Recv != nil {
					receiver := roomTypeName(decl.Recv.List[0].Type)
					if receiver == nil || !receiver.IsExported() {
						continue
					}
					name = receiver.Name + "." + name
				}
				names = append(names, name)
				visit(name, decl.Type)
			case *ast.GenDecl:
				visitRoomGenDecl(t, decl, &names, visit)
			}
		}
	}
	slices.Sort(names)
	slices.Sort(leaks)
	return slices.Compact(names), slices.Compact(leaks)
}

func visitRoomGenDecl(t *testing.T, decl *ast.GenDecl, names *[]string, visit func(string, ast.Expr)) {
	t.Helper()
	for _, spec := range decl.Specs {
		switch spec := spec.(type) {
		case *ast.TypeSpec:
			if !spec.Name.IsExported() {
				continue
			}
			name := spec.Name.Name
			*names = append(*names, name)
			visit(name, spec.Type)
			if spec.TypeParams != nil {
				for _, field := range spec.TypeParams.List {
					visit(name, field.Type)
				}
			}
		case *ast.ValueSpec:
			for _, id := range spec.Names {
				if !id.IsExported() {
					continue
				}
				*names = append(*names, id.Name)
				require.NotNil(t, spec.Type, "%s needs an explicit type so this test can audit it", id.Name)
				visit(id.Name, spec.Type)
			}
		}
	}
}

func rawRoomImport(importPath string) bool {
	return strings.HasPrefix(importPath, "github.com/nats-io/") || strings.HasSuffix(importPath, "/jetstream") ||
		strings.HasPrefix(importPath, "github.com/sjawhar/envoy/internal/")
}

func roomTypeName(expr ast.Expr) *ast.Ident {
	switch expr := expr.(type) {
	case *ast.Ident:
		return expr
	case *ast.StarExpr:
		return roomTypeName(expr.X)
	case *ast.SelectorExpr:
		return expr.Sel
	case *ast.IndexExpr:
		return roomTypeName(expr.X)
	case *ast.IndexListExpr:
		return roomTypeName(expr.X)
	default:
		return nil
	}
}
