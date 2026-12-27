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
		"BucketMissing", "ConnectKeptExpiries", "ConnectPrivateProjects", "ConnectRooms", "ConnectsAsStaticUser", "ErrClosed", "ErrLostWithConnection", "ErrNoDeadline", "ErrNoResponders", "ErrNotRoomSubject", "ErrReconnecting", "ErrRefused", "ErrRepliesDropped", "ErrTooLarge",
		"KeptExpiries", "KeptExpiries.Close", "KeptExpiries.Next",
		"KeptExpiryEvent", "KeptExpiryEvent.Data", "KeptExpiryEvent.DeliveryID", "KeptExpiryEvent.Sequence", "KeptExpiryEvent.Subject",
		"PrivateProjects", "PrivateProjects.Close", "PrivateProjects.Connected", "PrivateProjects.Sync",
		"PrivateProjectsSync", "PrivateProjectsSync.Deleted", "PrivateProjectsSync.Put",
		"QueueBound", "QueueBound.Bytes", "QueueBound.Messages",
		"Replies", "Replies.Dropped", "Replies.Read",
		"RoomDrops", "RoomDrops.Channel", "RoomDrops.Queue", "RoomDrops.Unverified",
		"RoomMessage", "RoomMessage.Data", "RoomMessage.Subject",
		"RoomPattern", "RoomRetained", "RoomRetained.ChannelMessages", "RoomRetained.QueueBytes", "RoomRetained.QueueMessages",
		"RoomSubject", "RoomSubjectPrefix", "RoomSubscription", "RoomSubscription.Close", "RoomSubscription.Done",
		"RoomSubscription.Dropped", "RoomSubscription.Lost", "RoomSubscription.PeakRetained", "RoomSubscription.Retained",
		"Rooms", "Rooms.Close", "Rooms.Connected", "Rooms.ConnectionChanged", "Rooms.MaxPayload", "Rooms.Publish", "Rooms.Reply", "Rooms.Request", "Rooms.Subscribe",
		"AllowRemoteEnvVar", "CIRecordWrite", "CIRecordWrite.Created", "CIRecordWrite.Key", "CIRecordWrite.Revision", "CIRecordWrite.Value",
		"CIRecordRevisions", "CIRecordRevisions.Revisions", "CIRecordRevisions.Run", "CIRecords", "CIRecords.Head", "CIStateBucket", "ClassifyKeptCopy", "ConnLockWait", "ConnectCommand", "ConnectPublisher",
		"DispatchCICopiesPosition", "DispatchCIDurable", "DispatchCINotificationsDurable", "DispatchDeliveryDurable",
		"DispatchJobDurable", "DispatchLegionStateDurable", "DispatchPostEventID", "ErrForwardStoredTooLate",
		"ForwardFenceAge", "ForwardStoredTooLate", "IsCASConflict",
		"Keep", "Keep.For", "Keep.Key", "Keep.Receipt", "Keep.Receipts", "Keep.Since",
		"KeptAttemptMsgID", "KeptCopyAttempt", "KeptCopyDispatchDelivery", "KeptCopyDispatchKept", "KeptCopyExpiry",
		"KeptCopyExpiry.Attempt", "KeptCopyExpiry.CopyKind", "KeptCopyExpiry.DedupeKey", "KeptCopyExpiry.DroppedAt",
		"KeptCopyExpiry.EventID", "KeptCopyExpiry.ForwardUnconfirmed", "KeptCopyExpiry.KeepFor", "KeptCopyExpiry.KeptAt",
		"KeptCopyExpiry.Role", "KeptCopyExpiry.Sequence", "KeptCopyExpiry.SourceEventID", "KeptCopyKind", "KeptCopyKind.IsDispatch",
		"KeptCopyOutbox", "KeptCopySession", "KeptCopyUnanswered", "KeptExpiredSubject", "KeptExpiredSubjectPrefix", "KeptExpiryMsgID", "KeptMsgID",
		"KeptReceipt", "KeptReceipt.ID", "KeptReceipt.Key", "KeptReceipt.Role", "KeptRoleClaimWindow",
		"KeptRoleCursor", "KeptRoleCursor.ClaimOutstanding", "KeptRoleCursor.Claiming", "KeptRoleCursor.DeadLetter",
		"KeptRoleCursor.EndID", "KeptRoleCursor.ForwardUnconfirmed", "KeptRoleCursor.Kept", "KeptRoleSubject",
		"ListenerSpelling", "MsgIDKey", "MsgKey", "MsgKey.String", "NotificationStreamState", "NotificationStreamState.Epoch",
		"NotificationStreamState.FirstSeq", "NotificationStreamState.FirstTime", "NotificationStreamState.LastSeq",
		"NotificationStreamState.LastTime", "NotificationStreamState.MaxAge", "NotificationStreamState.Now",
		"ParseDispatchPostEventID", "ParseNATSReplicas", "PublishDedupePrefix", "Publisher",
		"Publisher.AwaitConnected", "Publisher.CIRecordRevisions", "Publisher.CIRecords", "Publisher.CIStreamInfo", "Publisher.ConnectionUp", "Publisher.DeliveryDurableProgress",
		"Publisher.FirstStoredAfter", "Publisher.NextStoredKeptRole", "Publisher.NotificationSequenceMissing", "Publisher.NotificationStreamInfo",
		"Publisher.NotificationStreamProgress", "Publisher.OpenRedeliveryState", "Publisher.ReadKeptRoleCursor", "Publisher.RoleReads",
		"Publisher.StreamExists", "Publisher.StreamID", "Publisher.WatchCIRecords",
		"PublisherClocks", "PublisherClocks.Acknowledgement", "PublisherClocks.KeepPeriod", "PublisherClocks.Window",
		"RedeliveryEntry", "RedeliveryEntry.Key", "RedeliveryEntry.Revision", "RedeliveryEntry.Value",
		"RedeliveryState", "RedeliveryState.Create", "RedeliveryState.Delete", "RedeliveryState.Get", "RedeliveryState.Put",
		"RedeliveryState.ScanPending", "RedeliveryState.ScanRecords", "RedeliveryState.Update",
		"ReplicasEnvVar", "RequestTimeout", "ResolutionTooOld", "RoleLapsed", "RoleLive", "RoleReads", "RoleReads.Resolve", "RoleReads.WatchControllerClaims",
		"RoleResolution", "RoleResolution.ClaimRevision", "RoleResolution.Holder", "RoleResolution.HolderClaimedAt",
		"RoleResolution.HolderClientInstanceID", "RoleResolution.HolderEpoch", "RoleResolution.HolderHandedBack",
		"RoleResolution.HolderState", "RoleResolution.LastSeen", "RoleResolution.State", "RoleUnclaimed",
		"StoredKeptRoleCursor", "StoredKeptRoleCursor.Cursor", "StoredKeptRoleCursor.Sequence", "StoredKeptRoleCursor.Written",
		"StoredMessage", "StoredMessage.Data", "StoredMessage.Keep", "StoredMessage.MsgID", "StoredMessage.Sequence", "StoredMessage.Subject",
		"StoredMessage.Time", "Stream", "StreamEpoch", "ValidRoleClaimKey",
		"CIConsumerState", "CIConsumerState.AckFloorStreamSeq", "CIConsumerState.Created", "CIConsumerState.DeliveredStreamSeq",
		"CIConsumerState.Exists", "CIConsumerState.FilterSubject", "CIConsumerState.FilterSubjects", "CIConsumerState.NumAckPending",
		"CIConsumerState.NumPending", "CIConsumerState.StreamAbsent",
		"ErrClickHouseDurableUnread",
		"MergeStateAnswer", "MergeStateAnswer.Base", "MergeStateAnswer.Head", "MergeStateAnswer.Mergeable",
		"MergeStateAnswer.Number", "MergeStateAnswer.Owner", "MergeStateAnswer.Repo", "MergeStateAnswer.State",
		"MergeStateCallbacks", "MergeStateCallbacks.Installations", "MergeStateCallbacks.Query", "MergeStateCallbacks.Repositories",
		"MergeStateInstallation", "MergeStateInstallation.AccountLogin", "MergeStateInstallation.ID",
		"MergeStatePassInterval", "MergeStateReader", "MergeStateReader.Pass",
		"Publisher.CIConsumerInfo", "Publisher.CIConsumerInfoOn", "Publisher.ClickHouseDurableReads",
		"Publisher.MergeStateReader", "Publisher.PublishGithubRate",
		"ReadMergeStates", "RedeliveryState.RefusesRead", "RedeliveryState.RefusesWrite",
		"AckAllPolicy", "AckExplicitPolicy", "AckFlowControlPolicy", "AckNonePolicy", "AckPolicy",
		"DeliverAllPolicy", "DeliverByStartSequencePolicy", "DeliverByStartTimePolicy", "DeliverLastPerSubjectPolicy",
		"DeliverLastPolicy", "DeliverNewPolicy", "DeliverPolicy", "ReplayInstantPolicy", "ReplayOriginalPolicy", "ReplayPolicy",
		"ConsumerConfig", "ConsumerConfig.AckPolicy", "ConsumerConfig.AckWait", "ConsumerConfig.BackOff",
		"ConsumerConfig.DeliverGroup", "ConsumerConfig.DeliverPolicy", "ConsumerConfig.DeliverSubject", "ConsumerConfig.Description",
		"ConsumerConfig.Durable", "ConsumerConfig.FilterSubject", "ConsumerConfig.FilterSubjects", "ConsumerConfig.FlowControl",
		"ConsumerConfig.HeadersOnly", "ConsumerConfig.Heartbeat", "ConsumerConfig.InactiveThreshold", "ConsumerConfig.MaxAckPending",
		"ConsumerConfig.MaxDeliver", "ConsumerConfig.MaxRequestBatch", "ConsumerConfig.MaxRequestExpires", "ConsumerConfig.MaxRequestMaxBytes",
		"ConsumerConfig.MaxWaiting", "ConsumerConfig.MemoryStorage", "ConsumerConfig.Metadata", "ConsumerConfig.Name",
		"ConsumerConfig.OptStartSeq", "ConsumerConfig.OptStartTime", "ConsumerConfig.RateLimit", "ConsumerConfig.ReplayPolicy",
		"ConsumerConfig.Replicas", "ConsumerConfig.SampleFrequency",
		"ConsumerInfo", "ConsumerInfo.AckFloor", "ConsumerInfo.Config", "ConsumerInfo.Created", "ConsumerInfo.Delivered",
		"ConsumerInfo.Name", "ConsumerInfo.NumAckPending", "ConsumerInfo.NumPending", "ConsumerInfo.NumRedelivered",
		"ConsumerInfo.NumWaiting", "ConsumerInfo.PushBound", "ConsumerInfo.Stream",
		"ConsumerSequence", "ConsumerSequence.Consumer", "ConsumerSequence.Last", "ConsumerSequence.Stream",
		"MessageSequence", "MessageSequence.Consumer", "MessageSequence.Stream",
		"MessageMetadata", "MessageMetadata.Consumer", "MessageMetadata.Domain", "MessageMetadata.NumDelivered",
		"MessageMetadata.NumPending", "MessageMetadata.Sequence", "MessageMetadata.Stream", "MessageMetadata.Timestamp",
		"DurableMessage", "DurableMessage.Ack", "DurableMessage.AckSync", "DurableMessage.Data", "DurableMessage.Header",
		"DurableMessage.InProgress", "DurableMessage.Metadata", "DurableMessage.Nak", "DurableMessage.NakWithDelay", "DurableMessage.Subject",
		"DurableSubscription", "DurableSubscription.Closed", "DurableSubscription.IsValid", "DurableSubscription.Unsubscribe",
		"Publisher.DeliveryConsumer", "Publisher.JobConsumer", "Publisher.LegionStateConsumer",
		"PushConsumer", "PushConsumer.Bind", "PushConsumer.ConfirmMarked", "PushConsumer.ConnectionChanged", "PushConsumer.ConnectionUp",
		"PushConsumer.Create", "PushConsumer.Delete", "PushConsumer.Drain", "PushConsumer.Info", "PushConsumer.InfoWhileHeld",
		"PushConsumer.MarkUnconfirmed", "PushConsumer.NewInbox", "PushConsumer.ReleaseFailed", "PushConsumer.Sever", "PushConsumer.Update",
		"ConnectIntake", "IntakeWriteDeadline",
		"DispatchMergeBotRunnerDurable", "StreamIDMetadataKey", "WebhookRedeliveryBucket",
		"PrivateProjectsBucket", "PrivateProjectsSyncedKey", "SessionBucket", "KnownSessionBucket", "RoleClaimBucket", "CIStateBucketMaxAge",
		"ErrNoStreamID", "ErrDurableExists", "ErrRemoteNATS", "ErrSubscriptionHeld", "ErrInvalidKey", "ErrInvalidSubject",
		"DefaultDrainTimeout", "ErrConsumerNotFound", "ErrConnectionClosed", "ErrReconnectBufExceeded",
		"ConsumerInfo.AcknowledgedThrough", "PushConsumer.ConfirmMarkedWithin", "PushConsumer.StreamBoundsWhileHeld",
		"Reconnected", "MetadataGeneration", "OwnMetadata", "CIConsumerState.Config", "DispatchCIDurableConfig", "CIDurableDifferences",
		"Publisher.CreateCIDurable", "Publisher.UpdateCIDurable", "Publisher.FetchCIFrom",
		"CIMessage", "CIMessage.Subject", "CIMessage.Data", "CIMessage.Header", "CIMessage.StreamSeq", "CIMessage.ConsumerSeq",
		"CIMessage.Published", "CIMessage.NumDelivered", "CIMessage.Ack", "CIMessage.Nak", "CIMessage.NakWithDelay", "CIMessage.InProgress",
		"Publisher.MergeBotRunnerConsumer", "RunnerConsumer", "RunnerConsumer.Info", "RunnerConsumer.Create", "RunnerConsumer.Update", "RunnerConsumer.Bind",
		"RunnerPull", "RunnerPull.Fetch", "RunnerPull.Close", "ErrTimeout",
		"AwaitPublication", "DispatchTopicPrefix", "EnvelopeMsgIDOn", "ForwardMsgID", "SessionGone", "StoredMsgID", "StreamCaptures",
		"ErrNoPublicationID", "ErrNotAcknowledged", "ErrNotCaptured", "ErrPublicationRefused", "ErrPublishDenied", "ErrPublishUnconfirmed",
		"ErrStreamFull", "ErrUnacknowledged", "ErrUnavailable", "ErrWindowDeadline",
		"ForwardOptions", "ForwardOptions.MsgID", "ForwardOptions.Timeout",
		"PublishWindow", "PublishWindow.ForwardToSession", "PublishWindow.Probe", "PublishWindow.PublishAsync", "PublishWindow.PublishStoredAsync",
		"Publisher.Close", "Publisher.Connected", "Publisher.ConnectionChanged", "Publisher.FirstStoredSequence", "Publisher.Publish",
		"Publisher.PublishAckWithin", "Publisher.PublishReportingDuplicate", "Publisher.PublishReportingDuplicateWithin",
		"Publisher.PublishStoredAck", "Publisher.PublishWithin", "Publisher.WindowUntil",
		"StoredAck", "StoredAck.Duplicate", "StoredAck.Resent", "StoredAck.Sequence",
		"CIPurgeGap", "CIPurgeGap.First", "CIPurgeGap.From", "CIPurgeGap.Last",
		"CIPurgeOperator", "CIPurgeOperator.CheckCIPurgePlan", "CIPurgeOperator.Close", "CIPurgeOperator.InspectCIPurge", "CIPurgeOperator.PurgeCIThrough",
		"CIPurgePlan", "CIPurgePlan.At", "CIPurgePlan.ConsumerCreated", "CIPurgePlan.Cutoff", "CIPurgePlan.Epoch", "CIPurgePlan.Gap", "ConnectCIPurgeOperator",
		"ConnectRoleService", "RoleService", "RoleService.Close", "RoleService.Request", "ErrNobodyListens", "ErrNotRoleServiceEndpoint",
		"RoleServiceAnswer", "RoleServiceAnswer.Body", "RoleServiceAnswer.Headers", "RoleServiceAnswer.ReplySubject", "RoleServiceAnswer.Subject",
		"ConnectSessionReplies", "SessionReplies", "SessionReplies.Close", "SessionReplies.Disconnected", "SessionReplies.RequestSessionReply",
		"SessionReplies.SubscribeFrames", "SessionReplies.TellSession", "SessionReplyFamily", "SessionReplyInbox", "SessionReplyPrefixed",
		"SessionRequest", "SessionRequest.Body", "SessionRequest.Family", "SessionRequest.RequireConnected", "SessionRequest.SessionID",
	}
	slices.Sort(want)
	require.Equal(t, want, names, "review any change to the public API")

	helperNames, helperLeaks := readRoomAPI(t, "envoybustest")
	require.Empty(t, helperLeaks, "migration helper API mentions raw types")
	require.Equal(t, []string{"SeedOwedMergeState"}, helperNames, "review any change to the migration helper API")

	_, leaks = readRoomAPI(t, "testdata/rawapi")
	require.Equal(t, []string{"AliasLeak", "CallbackLeak", "EmbeddedLeak.Conn", "FieldLeak.Raw", "LocalAliasLeak", "LocalCallbackLeak", "ParameterLeak", "ResultLeak"}, leaks)
}

func readRoomAPI(t *testing.T, dir string) (names, leaks []string) {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	require.NoError(t, err)
	require.NotEmpty(t, paths, "UNKNOWN: %s holds no Go file, so the check would read nothing", dir)
	localTypes := make(map[string]ast.Expr)
	localImports := make(map[string]map[string]string)
	for _, goFile := range paths {
		if strings.HasSuffix(goFile, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), goFile, nil, 0)
		require.NoError(t, err)
		imports := make(map[string]string)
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
			imports[alias] = importPath
		}
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range gen.Specs {
				if spec, ok := spec.(*ast.TypeSpec); ok {
					localTypes[spec.Name.Name], localImports[spec.Name.Name] = spec.Type, imports
				}
			}
		}
	}
	var reachesRaw func(ast.Expr, map[string]string, map[string]bool) bool
	reachesRaw = func(expr ast.Expr, imports map[string]string, active map[string]bool) bool {
		leaks := false
		ast.Inspect(expr, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.StructType:
				for _, field := range node.Fields.List {
					exported := len(field.Names) == 0
					for _, id := range field.Names {
						exported = exported || id.IsExported()
					}
					if exported && reachesRaw(field.Type, imports, active) {
						leaks = true
					}
				}
				return false
			case *ast.SelectorExpr:
				if id, ok := node.X.(*ast.Ident); ok && rawRoomImport(imports[id.Name]) {
					leaks = true
				}
				return false
			case *ast.Ident:
				if target, ok := localTypes[node.Name]; ok && !active[node.Name] {
					active[node.Name] = true
					leaks = leaks || reachesRaw(target, localImports[node.Name], active)
					delete(active, node.Name)
				}
			}
			return !leaks
		})
		return leaks
	}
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
			_, fieldsOnly := expr.(*ast.StructType)
			leaked := !fieldsOnly && reachesRaw(expr, imports, make(map[string]bool))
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
