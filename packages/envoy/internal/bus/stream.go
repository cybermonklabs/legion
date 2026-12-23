package bus

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/natsversion"
	"github.com/sjawhar/envoy/topology"
)

const Stream = "ENVOY_NOTIFICATIONS"

const StreamIDMetadataKey = consumernames.StreamIdentityMetadataKey

const (
	// InterestBucket holds each session's interests, the topics it subscribes to, keyed by session
	// id (internal/store). A stopped row keeps its topics for the next registration, but
	// names no listener and does not route delivery.
	InterestBucket          = "envoy_interests"
	RoleClaimBucket         = "envoy_roles"
	SessionBucket           = "envoy_sessions"
	KnownSessionBucket      = "envoy_known_sessions"
	CIStateBucket           = cievidence.BucketName
	MergeStateBucket        = "envoy_merge_state"
	LegionAgentBucket       = "legion_agents"
	DPoPProofBucket         = "envoy_dpop_proofs"
	WebhookRedeliveryBucket = "envoy_webhook_redelivery"
	ListenerStateBucket     = topology.ListenerStateBucket
	LastSeenBucket          = "envoy_last_seen"
	ConsumerRepairsBucket   = "envoy_consumer_repairs"
	PrivateProjectsBucket   = topology.PrivateProjectsBucket
)

func ListenerBuckets() []string {
	return []string{InterestBucket, RoleClaimBucket, SessionBucket, KnownSessionBucket, LegionAgentBucket, CIStateBucket, MergeStateBucket, DPoPProofBucket}
}

func CopiedBuckets() []string {
	return []string{InterestBucket, RoleClaimBucket, SessionBucket, KnownSessionBucket, CIStateBucket}
}

const (
	SessionBucketMaxAge      = 2 * time.Hour
	KnownSessionBucketMaxAge = 30 * 24 * time.Hour
	CIStateBucketMaxAge      = 7 * 24 * time.Hour
)

func CopiedBucketConfig(bucket string, replicas int) (nats.KeyValueConfig, bool) {
	config := nats.KeyValueConfig{Bucket: bucket, Replicas: replicas, Storage: nats.FileStorage}
	switch bucket {
	case InterestBucket, RoleClaimBucket:
	case SessionBucket:
		config.TTL = SessionBucketMaxAge
	case KnownSessionBucket:
		config.TTL = KnownSessionBucketMaxAge
	case CIStateBucket:
		config.TTL = CIStateBucketMaxAge
	default:
		return nats.KeyValueConfig{}, false
	}
	return config, true
}

const LastSeenPrefix = "seen."

func ListenerLeaseKey(machineID string) string {
	return "lease." + listenerStateToken(ListenerDurable(machineID))
}

func ListenerLedgerPrefix(durable string) string {
	return "delivery." + listenerStateToken(durable) + "."
}

func ListenerHandBackPrefix(durable string) string {
	return "handback." + listenerStateToken(durable) + "."
}

func listenerStateToken(durable string) string {
	keySafe := func(c byte) bool {
		return c == '-' || c == '/' || c == '_' || c == '=' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
	}
	escape := false
	for i := range len(durable) {
		if !keySafe(durable[i]) {
			escape = true
			break
		}
	}
	if !escape {
		return durable
	}
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(3 * len(durable))
	for i := range len(durable) {
		if c := durable[i]; keySafe(c) {
			b.WriteByte(c)
		} else {
			b.WriteByte('/')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&0x0f])
		}
	}
	return b.String()
}

const NotificationTopicPrefix = "notifications."

const ExceptionTopicPrefix = NotificationTopicPrefix + "envoy.exceptions."

const DispatchTopicPrefix = NotificationTopicPrefix + "dispatch."

const LegionWakeTopic = NotificationTopicPrefix + "legion.wake"

func IsLegionWakeSubject(topic string) bool {
	if topic == LegionWakeTopic {
		return true
	}
	rest, legion := strings.CutPrefix(topic, contracts.LegionNoticeTopicPrefix)
	token, wake := strings.CutSuffix(rest, ".wake")
	return legion && wake && token != "" && !strings.Contains(token, ".")
}

func LegionReportSubject(project string) string {
	return contracts.LegionNoticeTopicPrefix + project + ".reports"
}

func IsLegionReportSubject(topic string) bool {
	rest, legion := strings.CutPrefix(topic, contracts.LegionNoticeTopicPrefix)
	token, report := strings.CutSuffix(rest, ".reports")
	return legion && report && token != "" && !strings.Contains(token, ".")
}

const DispatchDeliveryDurable = consumernames.DispatchDeliveryDurable

const DispatchJobDurable = consumernames.DispatchJobDurable

const DispatchLegionStateDurable = "legion-state-events"

const DispatchMergeBotRunnerDurable = "merge-bot-runner-events"

const ClickHouseDurable = "clickhouse-notifications"

func ListenerDurable(machineID string) string {
	return listenerName(consumernames.ListenerDurablePrefix, machineID)
}

func ListenerQueue(machineID string) string {
	return listenerName("envoy-listener-", machineID)
}

func ListenerSpelling(machineID string) string {
	return listenerName("", machineID)
}

const listenerNameRefused = " \t\r\n\f.*>\\/"

const machineIDEscape = '%'

const maxConsumerNameBytes = 255

func listenerName(prefix, machineID string) string {
	if !strings.ContainsAny(machineID, listenerNameRefused) {
		return prefix + machineID
	}
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(prefix) + 3*len(machineID))
	b.WriteString(prefix)
	for i := range len(machineID) {
		switch c := machineID[i]; {
		case c == ' ':
			b.WriteByte('-')
		case strings.IndexByte(listenerNameRefused, c) >= 0:
			b.WriteByte(machineIDEscape)
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&0x0f])
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func CheckListenerMachineID(machineID string) error {
	if err := checkMachineIDEscape(machineID); err != nil {
		return err
	}
	if n := len(ListenerDurable(machineID)); n > maxConsumerNameBytes {
		return fmt.Errorf("makes the durable name listener-<id> %d bytes long, over NATS's %d-byte limit for a consumer name", n, maxConsumerNameBytes)
	}
	return nil
}

func CheckFreshListenerMachineID(machineID string) error {
	if err := checkMachineIDEscape(machineID); err != nil {
		return err
	}
	if n := len(ListenerDurable(machineID)) + len("~") + consumernames.FreshSuffixLength; n > maxConsumerNameBytes {
		return fmt.Errorf("makes the fresh durable name listener-<id>~<%d characters> %d bytes long in the fresh naming mode (%s=%s), over NATS's %d-byte limit for a consumer name",
			consumernames.FreshSuffixLength, n, consumernames.ModeEnvVar, consumernames.ModeFresh, maxConsumerNameBytes)
	}
	return nil
}

func CheckListenerMachineIDInMode(machineID string, mode consumernames.Mode) error {
	if mode == consumernames.ModeFresh {
		return CheckFreshListenerMachineID(machineID)
	}
	return CheckListenerMachineID(machineID)
}

func checkMachineIDEscape(machineID string) error {
	if strings.ContainsRune(machineID, machineIDEscape) {
		return fmt.Errorf("holds %q, which starts an escape in the listener's NATS names, so another machine id can give the same names", machineIDEscape)
	}
	return nil
}

const RoleLaneQueue = "envoy-roles"

const DeliverSubjectPrefix = NotificationTopicPrefix + "envoy.deliver."

func DeliverSubject(sessionID string) string {
	return DeliverSubjectPrefix + sessionID
}

const RelayReplyPrefix = NotificationTopicPrefix + "envoy.relayreply."

func SessionReplySubject(inbox, sessionID string) string {
	return inbox + "." + sessionID + "." + rand.Text()
}

func SessionReplies(sessionID string) string {
	return nats.InboxPrefix + "*." + sessionID + ".>"
}

const ConnectionProbeHeader = "Envoy-Probe"

const KeptTopicPrefix = NotificationTopicPrefix + "envoy.kept."

const KeptRoleSubjectPrefix = KeptTopicPrefix + "role."

func KeptRoleSubject(role string) string {
	return KeptRoleSubjectPrefix + role
}

func KeptRoleCursorSubject(role string) string {
	return KeptTopicPrefix + "cursor." + role
}

const KeptRoleForPrefix = KeptTopicPrefix + "for."

func KeptRoleForSubject(keepFor time.Duration, role string) string {
	return keptRoleForSubject(keepFor, ".role.", role)
}

func KeptRoleForCursorSubject(keepFor time.Duration, role string) string {
	return keptRoleForSubject(keepFor, ".cursor.", role)
}

func keptRoleForSubject(keepFor time.Duration, kind, role string) string {
	var token [20]byte
	minutes := strconv.AppendInt(token[:0], int64(keepFor/time.Minute), 10)
	return KeptRoleForPrefix + string(minutes) + kind + role
}

func KeptRoleForSubjects(role string) string {
	return KeptRoleForPrefix + "*.role." + role
}

func ParseKeptRoleSubject(subject string) (role string, keepFor time.Duration, ok bool) {
	role, ok = strings.CutPrefix(subject, KeptRoleSubjectPrefix)
	if !ok {
		lane, isKeepTime := strings.CutPrefix(subject, KeptRoleForPrefix)
		if !isKeepTime {
			return "", 0, false
		}
		token, tail, _ := strings.Cut(lane, ".")
		role, ok = strings.CutPrefix(tail, "role.")
		if !ok || token == "" || token[0] < '1' || token[0] > '9' {
			return "", 0, false
		}
		minutes, err := strconv.Atoi(token)
		if err != nil || minutes > int(KeptRoleWindowMax/time.Minute) {
			return "", 0, false
		}
		keepFor = time.Duration(minutes) * time.Minute
	}
	first, second, qualified := strings.Cut(role, ".")
	if first == "" || qualified && (second == "" || strings.Contains(second, ".")) || strings.ContainsAny(role, "*>") {
		return "", 0, false
	}
	return role, keepFor, true
}

const streamDuplicateWindow = contracts.DeliveryDuplicateWindow

var streamSubjects = []string{
	"notifications.agent.>",
	DispatchTopicPrefix + ">",
	"notifications.github.>",
	"notifications.slack.>",
	"notifications.legion.>",
	"notifications.ghostwispr.>",
	"notifications.whatsapp.>",
	"notifications.team.>",
	ExceptionTopicPrefix + contracts.AgentTopicPrefix + ">",
	ExceptionTopicPrefix + "notifications.team.>",
}

var listenerOwnStreamLanes = []string{KeptTopicPrefix + ">", SessionResumeSubjectPrefix + ">", TakeoverSubjectPrefix + ">"}

func ListenerOwnLanes() []string {
	lanes := make([]string, len(listenerOwnStreamLanes))
	for i, lane := range listenerOwnStreamLanes {
		lanes[i] = listenerOwnLanePrefix(lane)
	}
	return lanes
}

func ListenerOwnLaneOf(topic string) string {
	for _, lane := range listenerOwnStreamLanes {
		if SubjectContains(lane, topic) {
			return listenerOwnLanePrefix(lane)
		}
	}
	return ""
}

func listenerOwnLanePrefix(lane string) string {
	return strings.TrimSuffix(lane, ">")
}

var readerOwnStreamLanes = []string{contracts.GithubRateTopicPrefix + ">"}

var streamCarriedSubjects = slices.Concat(streamSubjects, listenerOwnStreamLanes, readerOwnStreamLanes)

var privateStreamSubjects = []string{
	contracts.AgentTopicPrefix + ">",
	contracts.LegionNoticeTopicPrefix + ">",
	ExceptionTopicPrefix + contracts.AgentTopicPrefix + ">",
	ExceptionTopicPrefix + "notifications.team.>",
	KeptTopicPrefix + ">",
	SessionResumeSubjectPrefix + ">",
	TakeoverSubjectPrefix + ">",
}

func PrivateStreamSubjects() []string {
	return slices.Clone(privateStreamSubjects)
}

func ControllerNoticeRole(topic string) (string, bool) {
	project, found := strings.CutPrefix(topic, contracts.LegionNoticeTopicPrefix)
	if !found {
		return "", false
	}
	project, found = strings.CutSuffix(project, contracts.ControllerNoticeSuffix)
	if !found || project == "" || strings.ContainsAny(project, ".*>") {
		return "", false
	}
	return contracts.ControllerRoleToken(project), true
}

func ControllerNoticeLane(role string) (string, bool) {
	prefix, suffix, _ := strings.Cut(contracts.ControllerRoleToken("\x00"), "\x00")
	project, found := strings.CutPrefix(role, prefix)
	if !found {
		return "", false
	}
	if project, found = strings.CutSuffix(project, suffix); !found {
		return "", false
	}
	lane := contracts.LegionNoticeTopicPrefix + project + contracts.ControllerNoticeSuffix
	if named, isLane := ControllerNoticeRole(lane); !isLane || named != role {
		return "", false
	}
	return lane, true
}

func NamesControllerNoticeLane(topics []string) bool {
	return slices.ContainsFunc(topics, func(topic string) bool {
		_, lane := ControllerNoticeRole(topic)
		return lane
	})
}

func IsTaskSubagentAgentTopic(topic string) bool {
	rest, ok := strings.CutPrefix(topic, contracts.AgentTopicPrefix)
	if !ok {
		return false
	}
	_, target, _ := strings.Cut(rest, ".")
	return strings.HasPrefix(rest, contracts.TaskSubagentPrefix) || strings.HasPrefix(target, contracts.TaskSubagentPrefix)
}

// ReachesPrivateStreamSubject reports whether a topic sessionID registers as an interest reaches a
// private stream subject (privateStreamSubjects) that is not its own: it overlaps one under NATS
// wildcard rules (subjectsOverlap), so another session's inbox, a failed-delivery lane (a session's
// own included), another project's controller notice lane, and wildcards reaching any of them
// (notifications.>, notifications.*.<x>, notifications.envoy.>) count. It permits an exact
// task-subagent subject that names this session as parent, with no wildcard in either form. It
// also permits the session's agent subject, in either form (contracts.LegacyAgentSubject, and
// contracts.AgentSubject under a project, NoProject or a wildcard over every project, whose old
// form contracts.LegacyTwin reads back), and the controller notice lane of a project whose
// controller role roles names (ControllerNoticeRole), which its holder registers because a session
// receives what its own consumer delivers and nothing else, the lane's core subscription having
// gone with the rest of that receive path. roles is what the session holds, as each controller
// role's own claim record says (store.Registry's controllerLaneRoles, which reads the record of
// every lane's role from the claim bucket rather than the listener's copy of the claims), so a
// session that lost the role loses the lane at its next registration. A session id holding `*` or
// `>` makes a wildcard of its "own" agent subject, which is no session's alone and counts too.
func ReachesPrivateStreamSubject(sessionID, topic string, roles []string) bool {
	if !OverlapsPrivateStreamSubject(topic) {
		return false
	}
	if role, lane := ControllerNoticeRole(topic); lane {
		return !slices.Contains(roles, role)
	}
	if IsTaskSubagentAgentTopic(topic) {
		owner, ok := contracts.TaskSubagentTopicOwner(topic)
		return !ok || owner != sessionID || strings.ContainsAny(topic, "*>")
	}
	own := contracts.LegacyAgentSubject(sessionID)
	twin, _ := contracts.LegacyTwin(topic)
	return (topic != own && twin != own) || strings.ContainsAny(sessionID, "*>")
}

func OverlapsPrivateStreamSubject(topic string) bool {
	return slices.ContainsFunc(privateStreamSubjects, func(private string) bool { return subjectsOverlap(topic, private) })
}

func StreamSubjects() []string {
	return slices.Clone(streamSubjects)
}

func StreamCarriedSubjects() []string {
	return slices.Clone(streamCarriedSubjects)
}

func StreamCaptures(topic string) bool {
	for _, subject := range streamCarriedSubjects {
		prefix := strings.TrimSuffix(subject, ">")
		if len(topic) > len(prefix) && strings.HasPrefix(topic, prefix) {
			return true
		}
	}
	return false
}

func subjectsCapture(subjects []string, topic string) bool {
	topicTokens := strings.Split(topic, ".")
	return slices.ContainsFunc(subjects, func(subject string) bool {
		subjectTokens := strings.Split(subject, ".")
		for index, token := range subjectTokens {
			if token == ">" {
				return len(topicTokens) > index
			}
			if index >= len(topicTokens) || (token != "*" && token != topicTokens[index]) {
				return false
			}
		}
		return len(subjectTokens) == len(topicTokens)
	})
}

func readStreamSubjects(js nats.JetStreamContext) ([]string, error) {
	info, err := js.StreamInfo(Stream)
	if err != nil {
		return nil, err
	}
	return info.Config.Subjects, nil
}

const streamConfigGeneration = 8

const streamGenerationKey = "dispatch.stream-generation"

const streamMaxConsumers = 24000

const streamMaxConsumersFloor = "v2.12.5"

const (
	streamMaxConsumersDefaultMajor = 2
	streamMaxConsumersDefaultMinor = 15
)

func (c *Client) connectedDefaultsAnUnsetCap(ctx context.Context, conn *nats.Conn) (bool, error) {
	version, err := c.versionRead()(ctx, conn)
	if err != nil {
		return false, err
	}
	return serverDefaultsAnUnsetCap(version), nil
}

func (c *Client) versionRead() func(context.Context, *nats.Conn) (string, error) {
	if c.connectedVersion == nil {
		return natsversion.ConnectedVersion
	}
	return c.connectedVersion
}

func withConnectedVersion(read func(context.Context, *nats.Conn) (string, error)) ConnectOption {
	return clientOption(func(o *connectOpts) { o.connectedVersion = read })
}

func serverDefaultsAnUnsetCap(serverVersion string) bool {
	major, rest, split := strings.Cut(strings.TrimPrefix(serverVersion, "v"), ".")
	if !split {
		return false
	}
	minor, _, _ := strings.Cut(rest, ".")
	gotMajor, gotMinor := versionNumber(major), versionNumber(minor)
	if gotMajor < 0 || gotMinor < 0 {
		return false
	}
	return gotMajor > streamMaxConsumersDefaultMajor ||
		(gotMajor == streamMaxConsumersDefaultMajor && gotMinor >= streamMaxConsumersDefaultMinor)
}

func versionNumber(field string) int {
	digits := 0
	for digits < len(field) && field[digits] >= '0' && field[digits] <= '9' {
		digits++
	}
	number, err := strconv.Atoi(field[:digits])
	if err != nil {
		return -1
	}
	return number
}

var streamCfg = &nats.StreamConfig{
	Name:         Stream,
	Subjects:     streamCarriedSubjects,
	Retention:    nats.LimitsPolicy,
	MaxConsumers: streamMaxConsumers,
	MaxAge:       streamDuplicateWindow,
	Duplicates:   streamDuplicateWindow,
	Discard:      nats.DiscardNew,
	Storage:      nats.FileStorage,
}

var roleLaneSubjects = []string{
	contracts.RoleTopicPrefix + ">",
	ExceptionTopicPrefix + contracts.RoleTopicPrefix + ">",
}

func RoleLane(topic string) bool {
	return subjectsCapture(roleLaneSubjects, topic)
}

func subjectCapturesRoleLanes(subject string) bool {
	return slices.ContainsFunc(roleLaneSubjects, func(roleLane string) bool { return subjectsOverlap(subject, roleLane) })
}

func streamCapturesRoleLanes(subjects []string) bool {
	return slices.ContainsFunc(subjects, subjectCapturesRoleLanes)
}

func purgeLegacyRoleMessages(js nats.JetStreamContext) error {
	for _, subject := range roleLaneSubjects {
		if err := js.PurgeStream(Stream, &nats.StreamPurgeRequest{Subject: subject}); err != nil {
			return err
		}
	}
	return nil
}

func consumerFilterSubjects(subjects []string) []string {
	lanes := slices.Concat(listenerOwnStreamLanes, readerOwnStreamLanes)
	return slices.DeleteFunc(slices.Clone(subjects), func(subject string) bool {
		return slices.ContainsFunc(lanes, func(lane string) bool {
			return subjectsOverlap(subject, lane)
		})
	})
}

func migrateLegacyConsumerFilters(js nats.JetStreamContext, subjects []string) error {
	for name := range js.ConsumerNames(Stream) {
		info, err := js.ConsumerInfo(Stream, name)
		if err != nil {
			return err
		}
		if info.Config.FilterSubject != "notifications.>" {
			continue
		}
		config := info.Config
		config.FilterSubject = ""
		config.FilterSubjects = consumerFilterSubjects(subjects)
		if _, err := js.UpdateConsumer(Stream, &config); err != nil {
			return err
		}
	}
	return nil
}

func migrateRoleLanesOffStream(js nats.JetStreamContext, oldConfig, newConfig *nats.StreamConfig) error {
	if !streamCapturesRoleLanes(oldConfig.Subjects) || streamCapturesRoleLanes(newConfig.Subjects) {
		return nil
	}
	if err := migrateLegacyConsumerFilters(js, newConfig.Subjects); err != nil {
		return err
	}
	return purgeLegacyRoleMessages(js)
}

func subjectsOverlap(a, b string) bool {
	return tokensOverlap(strings.Split(a, "."), strings.Split(b, "."))
}

func SubjectsOverlap(a, b string) bool {
	return subjectsOverlap(a, b)
}

func tokensOverlap(aTokens, bTokens []string) bool {
	for index := 0; index < len(aTokens) && index < len(bTokens); index++ {
		aToken, bToken := aTokens[index], bTokens[index]
		if aToken == ">" || bToken == ">" {
			return true
		}
		if aToken != "*" && bToken != "*" && aToken != bToken {
			return false
		}
	}
	return len(aTokens) == len(bTokens)
}

type streamReconciliation struct {
	subjects []string
	replaced []subjectReplacement
	foreign  []string
}

type subjectReplacement struct {
	dropped string
	kept    []string
}

func reconcileSubjects(deployed, own []string) streamReconciliation {
	result := streamReconciliation{subjects: make([]string, 0, len(deployed)+len(own))}
	for _, subject := range deployed {
		if subjectCapturesRoleLanes(subject) {
			continue
		}
		if !slices.Contains(own, subject) {
			var overlapping []string
			for _, ownSubject := range own {
				if subjectsOverlap(subject, ownSubject) {
					overlapping = append(overlapping, ownSubject)
				}
			}
			if len(overlapping) > 0 {
				result.replaced = append(result.replaced, subjectReplacement{dropped: subject, kept: overlapping})
				continue
			}
			result.foreign = append(result.foreign, subject)
		}
		result.subjects = append(result.subjects, subject)
	}
	for _, subject := range own {
		if !slices.Contains(result.subjects, subject) {
			result.subjects = append(result.subjects, subject)
		}
	}
	return result
}

func (r streamReconciliation) log(logger *slog.Logger) {
	for _, replacement := range r.replaced {
		logger.Warn("envoy nats stream subject replaced by an overlapping one", slog.String("dropped", replacement.dropped), slog.Any("kept", replacement.kept))
	}
	if len(r.foreign) > 0 {
		logger.Info("envoy nats stream keeps subjects this binary does not compile", slog.Any("subjects", r.foreign))
	}
}

type streamEnsure int

const (
	atStart streamEnsure = iota + 1
	atReconnect
)

func ensureStreamWithConfig(ctx context.Context, logger *slog.Logger, js nats.JetStreamContext, cfg *nats.StreamConfig, defaultsAnUnsetCap bool, at streamEnsure) ([]string, error) {
	ctx, cancel := hangGuard(ctx, startGuardOf(ctx))
	defer cancel()
	ctx = withReadLimit(ctx)
	limits := readLimitOf(ctx)
	read, create := Stream+" STREAM.INFO", Stream+" STREAM.CREATE"
	streamInfo := func() (*nats.StreamInfo, error) { return js.StreamInfo(Stream) }
	readStream := func() (*nats.StreamInfo, error) { return readAgain(ctx, logger, read, limits, streamInfo) }
	checkMessageTTL := func(current *nats.StreamInfo, mustBeEnabled bool) error {
		if !cfg.AllowMsgTTL {
			return nil
		}
		if current.Config.Retention != nats.LimitsPolicy {
			return fmt.Errorf("%s=true requires Limits retention on %s, found %s", NotificationsAllowMsgTTLEnvVar, Stream, current.Config.Retention)
		}
		if mustBeEnabled && !current.Config.AllowMsgTTL {
			return fmt.Errorf("%s=true: %s does not report allow_msg_ttl=true", NotificationsAllowMsgTTLEnvVar, Stream)
		}
		return nil
	}
	info, err := readStream()
	if errors.Is(err, nats.ErrStreamNotFound) {
		created := *cfg
		created.Metadata = stampGeneration(cfg.Metadata)
		created.Metadata[StreamIDMetadataKey] = id.New()
		var made *nats.StreamInfo
		made, err = sentAgain(ctx, logger, create, func() (*nats.StreamInfo, error) { return js.AddStream(&created) })
		if err == nil {
			if created.Replicas > 1 {
				err = awaitStreamLeader(ctx, logger, js, afterCreate, Stream)
			}
			if err != nil {
				return nil, err
			}
			if err := checkMessageTTL(made, true); err != nil {
				return nil, err
			}
			return created.Subjects, nil
		}
		if unanswered(err) || ctx.Err() != nil {
			return nil, namedRequest(create, err)
		}
		if !errors.Is(err, nats.ErrStreamNameAlreadyInUse) {
			return nil, refusedSettings(err, nil, &created)
		}
		info, err = awaitApplied(ctx, logger, "the stream",
			"envoy nats stream another start created has not reached the member yet, waiting", slog.String("stream", Stream), streamNotFound, readStream)
	}
	if unanswered(err) || ctx.Err() != nil {
		return nil, namedRequest(read, err)
	}
	if err != nil {
		return nil, err
	}
	if err := checkMessageTTL(info, false); err != nil {
		return nil, err
	}
	if leaderless(info) && at == atStart {
		if err := awaitStreamLeader(ctx, logger, js, afterOpen, Stream); err != nil {
			return nil, err
		}
	}
	if newerBuild(info) {
		if err := checkMessageTTL(info, true); err != nil {
			return nil, err
		}
		logLeftToNewerBuild(logger, info)
		return info.Config.Subjects, nil
	}
	if leftToTheRetentionDurable(ctx, info) {
		logLeftToTheRetentionDurable(logger, info)
		return info.Config.Subjects, nil
	}
	desired, reconciliation := reconciledStream(info, cfg, defaultsAnUnsetCap)
	if reflect.DeepEqual(desired, info.Config) {
		reconciliation.log(logger)
		return info.Config.Subjects, nil
	}
	written := func(step string, write func() error) error {
		_, answered, err := Bounded(ctx, nil, func() (struct{}, error) { return struct{}{}, write() })
		if !answered {
			return fmt.Errorf("%s %s: no answer when the wait ended: %w", step, Stream, context.Cause(ctx))
		}
		return err
	}
	migratingRoleLanes := streamCapturesRoleLanes(info.Config.Subjects) && !streamCapturesRoleLanes(desired.Subjects)
	if err := written("migrate", func() error { return migrateRoleLanesOffStream(js, &info.Config, &desired) }); err != nil {
		return nil, err
	}
	reconcile := func(current *nats.StreamInfo) (nats.StreamConfig, bool) {
		if leavesStreamAsItIs(ctx, current) || checkMessageTTL(current, false) != nil {
			return nats.StreamConfig{}, false
		}
		reconciled, _ := reconciledStream(current, cfg, defaultsAnUnsetCap)
		return reconciled, true
	}
	update, err := updateStream(ctx, logger, js, info, reconcile, func(again *nats.StreamInfo) bool {
		reconciled, write := reconcile(again)
		return write && reflect.DeepEqual(reconciled, again.Config)
	})
	switch {
	case err != nil && ctx.Err() != nil:
		return nil, fmt.Errorf("update %s: %w", Stream, err)
	case err != nil:
		return nil, refusedSettings(err, &update.from.Config, &update.sent)
	case update.declined:
		if err := checkMessageTTL(update.from, true); err != nil {
			return nil, err
		}
		if leaderless(update.from) && at == atStart {
			if err := awaitStreamLeader(ctx, logger, js, afterOpen, Stream); err != nil {
				return nil, err
			}
		}
		if newerBuild(update.from) {
			logLeftToNewerBuild(logger, update.from)
		} else {
			logLeftToTheRetentionDurable(logger, update.from)
		}
		return update.from.Config.Subjects, nil
	}
	_, reconciliation = reconciledStream(update.from, cfg, defaultsAnUnsetCap)
	reconciliation.log(logger)
	if update.sent.Replicas > info.Config.Replicas {
		if err := awaitStreamLeader(ctx, logger, js, afterRaise, Stream); err != nil {
			return nil, err
		}
	}
	if cfg.AllowMsgTTL && !update.from.Config.AllowMsgTTL {
		applied, err := readStream()
		if err != nil {
			return nil, fmt.Errorf("%s=true: read back %s: %w", NotificationsAllowMsgTTLEnvVar, Stream, err)
		}
		if err := checkMessageTTL(applied, true); err != nil {
			return nil, err
		}
	}
	if migratingRoleLanes {
		if err := written("purge", func() error { return purgeLegacyRoleMessages(js) }); err != nil {
			return nil, err
		}
	}
	return update.sent.Subjects, nil
}

type startGuardKey struct{}

func withStartGuard(ctx context.Context, guard time.Duration) context.Context {
	return context.WithValue(ctx, startGuardKey{}, guard)
}

func startGuardOf(ctx context.Context) time.Duration {
	if guard, ok := ctx.Value(startGuardKey{}).(time.Duration); ok && guard > 0 {
		return guard
	}
	return startHangGuard
}

func newerBuild(info *nats.StreamInfo) bool {
	return MetadataGeneration(info.Config.Metadata, streamGenerationKey) > streamConfigGeneration
}

func logLeftToNewerBuild(logger *slog.Logger, info *nats.StreamInfo) {
	logger.Info("envoy nats stream settings belong to a newer build, so this build leaves them as they are",
		slog.Int("deployed_generation", MetadataGeneration(info.Config.Metadata, streamGenerationKey)), slog.Int("own_generation", streamConfigGeneration))
}

func logLeftToTheRetentionDurable(logger *slog.Logger, info *nats.StreamInfo) {
	logger.Info("envoy nats stream runs interest retention at a lower generation and this client has not created its generation's retention durable, so it leaves the stream as it is",
		slog.Int("deployed_generation", MetadataGeneration(info.Config.Metadata, streamGenerationKey)), slog.Int("own_generation", streamConfigGeneration),
		slog.String("durable", RetentionDurable))
}

func MetadataGeneration(metadata map[string]string, key string) int {
	generation, err := strconv.Atoi(metadata[key])
	if err != nil {
		return 0
	}
	return generation
}

func OwnMetadata(deployed map[string]string, extra int) map[string]string {
	metadata := make(map[string]string, len(deployed)+extra)
	for key, value := range deployed {
		if !strings.HasPrefix(key, "_nats.") {
			metadata[key] = value
		}
	}
	return metadata
}

func stampGeneration(metadata map[string]string) map[string]string {
	stamped := maps.Clone(metadata)
	if stamped == nil {
		stamped = map[string]string{}
	}
	stamped[streamGenerationKey] = strconv.Itoa(streamConfigGeneration)
	return stamped
}

func reconciledStream(info *nats.StreamInfo, cfg *nats.StreamConfig, defaultsAnUnsetCap bool) (nats.StreamConfig, streamReconciliation) {
	reconciliation := reconcileSubjects(info.Config.Subjects, cfg.Subjects)
	desired := ownedStream(info, cfg, defaultsAnUnsetCap)
	desired.Subjects = reconciliation.subjects
	return desired, reconciliation
}

func keptStream(info *nats.StreamInfo, cfg *nats.StreamConfig, defaultsAnUnsetCap bool) nats.StreamConfig {
	kept := ownedStream(info, cfg, defaultsAnUnsetCap)
	kept.Subjects = keptSubjects(info.Config.Subjects, cfg.Subjects)
	return kept
}

func ownedStream(info *nats.StreamInfo, cfg *nats.StreamConfig, defaultsAnUnsetCap bool) nats.StreamConfig {
	owned := info.Config
	owned.AllowMsgTTL = owned.AllowMsgTTL || (cfg.AllowMsgTTL && owned.Retention == nats.LimitsPolicy)
	owned.Replicas = max(info.Config.Replicas, cfg.Replicas)
	if cfg.MaxBytes > 0 {
		owned.MaxBytes = max(info.Config.MaxBytes, cfg.MaxBytes)
	}
	if cfg.MaxConsumers > 0 && (info.Config.MaxConsumers > 0 || defaultsAnUnsetCap) {
		owned.MaxConsumers = max(info.Config.MaxConsumers, cfg.MaxConsumers)
	}
	owned.MaxAge = cfg.MaxAge
	owned.Duplicates = cfg.Duplicates
	owned.Discard = cfg.Discard
	owned.Metadata = stampGeneration(identifiedMetadata(info))
	return owned
}

func keptSubjects(deployed, own []string) []string {
	kept := slices.Clone(deployed)
	for _, subject := range own {
		if slices.ContainsFunc(kept, func(other string) bool { return subjectsOverlap(subject, other) }) {
			continue
		}
		kept = append(kept, subject)
	}
	return kept
}

type streamUpdate struct {
	from     *nats.StreamInfo
	sent     nats.StreamConfig
	declined bool
}

func updateStream(ctx context.Context, logger *slog.Logger, js nats.JetStreamContext, info *nats.StreamInfo, change func(*nats.StreamInfo) (nats.StreamConfig, bool), holds func(*nats.StreamInfo) bool) (streamUpdate, error) {
	name := info.Config.Name
	result := streamUpdate{from: info}
	for overlaps := 0; ; {
		update, write := change(result.from)
		if !write {
			result.declined = true
			return result, nil
		}
		result.sent = update
		_, answered, err := Bounded(ctx, nil, func() (*nats.StreamInfo, error) { return js.UpdateStream(&update) })
		switch {
		case !answered:
			return result, fmt.Errorf("the update drew no answer when the wait ended: %w", context.Cause(ctx))
		case overlapRefused(err):
			overlaps++
		case !unanswered(err):
			return result, err
		}
		limit := readLimitOf(ctx)
		awaitReconnect(ctx, limit.clock, err)
		again, readErr := readAgain(ctx, logger, name+" STREAM.INFO", limit, func() (*nats.StreamInfo, error) { return js.StreamInfo(name) })
		switch {
		case readErr == nil && holds(again):
			return result, nil
		case readErr != nil:
			return result, fmt.Errorf("%w, and the read after it: %w", err, readErr)
		case overlaps == overlapSends:
			return result, err
		}
		if ended := pause(ctx, bucketAppliedInterval); ended != nil {
			return result, fmt.Errorf("%w, and the wait ended before it was sent again: %w", err, ended)
		}
		result.from = again
	}
}

const overlapSends = 5

const jsStreamSubjectOverlap = 10065

func overlapRefused(err error) bool {
	var apiErr *nats.APIError
	return errors.As(err, &apiErr) && apiErr.ErrorCode == jsStreamSubjectOverlap
}

const maxConsumersRefusal = "stream configuration update can not change MaxConsumers"

func maxConsumersRefused(err error) bool {
	return err != nil && strings.Contains(err.Error(), maxConsumersRefusal)
}

func unanswered(err error) bool {
	return errors.Is(err, nats.ErrTimeout) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrRequestLostWithConnection)
}

func refusedSettings(err error, deployed, request *nats.StreamConfig) error {
	if err == nil || unanswered(err) || errors.Is(err, context.Canceled) {
		return err
	}
	var settings []string
	if request.Replicas > 1 && (deployed == nil || request.Replicas != deployed.Replicas) {
		settings = append(settings, fmt.Sprintf("%s=%d", ReplicasEnvVar, request.Replicas))
	}
	if request.MaxBytes > 0 && (deployed == nil || request.MaxBytes != deployed.MaxBytes) {
		settings = append(settings, fmt.Sprintf("%s=%d", StreamMaxBytesEnvVar, request.MaxBytes))
	}
	if request.Name == Stream && request.AllowMsgTTL && (deployed == nil || !deployed.AllowMsgTTL) {
		settings = append(settings, NotificationsAllowMsgTTLEnvVar+"=true")
	}
	if deployed != nil && request.MaxConsumers != deployed.MaxConsumers {
		named := fmt.Sprintf("max_consumers %d", request.MaxConsumers)
		if maxConsumersRefused(err) {
			named += fmt.Sprintf(" (only nats-server %s and later can change it on an existing stream)", streamMaxConsumersFloor)
		}
		settings = append(settings, named)
	}
	if len(settings) == 0 {
		return err
	}
	return fmt.Errorf("%s: %w", strings.Join(settings, ", "), err)
}

func identifiedMetadata(info *nats.StreamInfo) map[string]string {
	metadata := maps.Clone(info.Config.Metadata)
	if metadata == nil {
		metadata = map[string]string{}
	}
	if metadata[StreamIDMetadataKey] == "" {
		metadata[StreamIDMetadataKey] = deployedStreamID(info.Created)
	}
	return metadata
}

func deployedStreamID(created time.Time) string {
	sum := sha256.Sum256([]byte(Stream + "\x00" + created.UTC().Format(time.RFC3339Nano)))
	return hex.EncodeToString(sum[:16])
}
