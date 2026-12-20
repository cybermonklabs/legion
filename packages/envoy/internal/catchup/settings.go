package catchup

import (
	"bytes"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/senderbudget"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsurl"
)

// The settings of envoy-catchup's table (Settings), which ReadSettings alone reads.
const (
	// NATSURLsSetting is the store account's NATS servers, which both connections dial.
	NATSURLsSetting = "ENVOY_CATCHUP_NATS_URLS"
	// AnswerCredentialsFileSetting names the file holding the answering identity's user nkey seed:
	// the connection the endpoints take requests on, which publishes their answers alone.
	AnswerCredentialsFileSetting = "ENVOY_CATCHUP_ANSWER_CREDENTIALS_FILE"
	// StoreCredentialsFileSetting names the file holding the storage identity's user nkey seed: the
	// connection that reads and writes the stores and publishes the frames, which takes no request.
	StoreCredentialsFileSetting = "ENVOY_CATCHUP_STORE_CREDENTIALS_FILE"
	// HealthPortSetting is the port /healthz, /readyz and /metrics are served on.
	HealthPortSetting = "ENVOY_CATCHUP_HEALTH_PORT"
	// ContextCapSetting is how many contexts one session may hold at once.
	ContextCapSetting = "ENVOY_CATCHUP_CONTEXT_CAP"
	// ClockSkewSetting is S, the bound on each replica's clock against the NATS servers'.
	ClockSkewSetting = "ENVOY_CATCHUP_CLOCK_SKEW"
	// ReadBoundSetting is D, the longest the reads of one request run.
	ReadBoundSetting = "ENVOY_CATCHUP_READ_BOUND"
	// MaxQueueAgeSetting is Q, the oldest a queued request may be when a replica takes it and still
	// runs it.
	MaxQueueAgeSetting = "ENVOY_CATCHUP_MAX_QUEUE_AGE"
	// ResponseThresholdSetting is R, the response threshold of the session export: the setting the
	// export list names (listenerwire.CatchupSessionExports), so the export the store account
	// renders and the bound this program checks are one value.
	ResponseThresholdSetting = listenerwire.CatchupResponseThresholdSetting
	// PageBytesSetting is the byte bound of one stored-read page.
	PageBytesSetting = "ENVOY_CATCHUP_PAGE_BYTES"
	// DrainLimitSetting is how long a stop may take.
	DrainLimitSetting = "ENVOY_CATCHUP_DRAIN_LIMIT"
	// NotificationsSoftLimitSetting is S of ENVOY_NOTIFICATIONS, at which the ordinary writes of
	// envoy_context_records stop.
	NotificationsSoftLimitSetting = "ENVOY_CATCHUP_NOTIFICATIONS_SOFT_LIMIT"
	// ReadingAgeSetting is τ, the oldest reading of ENVOY_NOTIFICATIONS' stored bytes an ordinary
	// write is admitted under.
	ReadingAgeSetting = "ENVOY_CATCHUP_READING_AGE"
	// WriterBytesSetting is B_w, the most unreflected bytes the replica's ordinary writes hold.
	WriterBytesSetting = "ENVOY_CATCHUP_WRITER_BYTES"
	// LandingWaitSetting is landing_wait, the longest a write waits for the record of a head value
	// to land in ENVOY_NOTIFICATIONS.
	LandingWaitSetting = "ENVOY_CATCHUP_LANDING_WAIT"
)

// The defaults and bounds of the table's rows. Settings writes each row's default and rule from
// them, and ReadSettings and Values.check hold each value to them.
const (
	defaultHealthPort = 8080
	// minContextCap is the parent design's "at least two simultaneous contexts".
	minContextCap    = 2
	defaultClockSkew = 5 * time.Minute
	minClockSkew     = 0
	// maxClockSkew bounds S: the host's answer over a missing head relies on S below one hour.
	maxClockSkew       = time.Hour
	defaultReadBound   = 5 * time.Minute
	minReadBound       = time.Second
	defaultMaxQueueAge = 5 * time.Minute
	minMaxQueueAge     = time.Second
	// defaultResponseThreshold is the export list's own default of R.
	defaultResponseThreshold = time.Duration(listenerwire.CatchupResponseThresholdDefaultMs) * time.Millisecond
	minResponseThreshold     = time.Second
	// defaultDrainLimit is the stored read's longest wait (native.StoredReadMaxWaitMs): a stop ends
	// every wait and hands every held request back at once, so its bound covers answering the
	// requests in flight.
	defaultDrainLimit = 30 * time.Second
	minDrainLimit     = time.Second
	// answerMinute is the minute after a request's reads end in which its replica publishes its
	// answer or gives it up, the last term of the bound Q + 2S + D + answerMinute on an answer's age.
	answerMinute       = time.Minute
	minReadingAge      = time.Nanosecond
	defaultLandingWait = 10 * time.Second
	minLandingWait     = time.Millisecond
)

// Settings is envoy-catchup's settings table: every setting the program reads, each with its type,
// its default, its rule and when it is required. ReadSettings reads these names and no other, and
// no package of the program reads the environment.
func Settings() []serviceboot.Setting {
	duration := func(minimum time.Duration) string {
		return fmt.Sprintf("Go duration such as 30s, at least %s", minimum)
	}
	bytesRule := "positive whole number of bytes"
	return []serviceboot.Setting{
		{Name: NATSURLsSetting, Type: "URL list", Default: "none", RuleText: "nonempty comma-separated NATS server URLs", Required: "always", Description: "the NATS servers of the store account, which both connections dial"},
		{Name: AnswerCredentialsFileSetting, Type: "file", Default: "none", RuleText: "readable file holding a user nkey seed", Required: "always", Description: "the answering identity, which takes the endpoints' requests and publishes only their answers"},
		{Name: StoreCredentialsFileSetting, Type: "file", Default: "none", RuleText: "readable file holding a user nkey seed", Required: "always", Description: "the storage identity, which reads and writes the stores and publishes the frames"},
		{Name: HealthPortSetting, Type: "port", Default: strconv.Itoa(defaultHealthPort), RuleText: "decimal port 1 to 65535", Description: "the port of /healthz, /readyz and /metrics"},
		{Name: ContextCapSetting, Type: "integer", Default: "none", RuleText: fmt.Sprintf("whole number from %d to %d", minContextCap, native.SessionContextsMaxIDs), Required: "always", Description: "the most contexts one session holds at once"},
		{Name: ClockSkewSetting, Type: "duration", Default: defaultClockSkew.String(), RuleText: fmt.Sprintf("%s and below %s", duration(minClockSkew), maxClockSkew), Description: "S, the bound on each replica's clock against the NATS servers'"},
		{Name: ReadBoundSetting, Type: "duration", Default: defaultReadBound.String(), RuleText: duration(minReadBound), Description: "D, the longest the reads of one request run before it answers and the library asks again"},
		{Name: MaxQueueAgeSetting, Type: "duration", Default: defaultMaxQueueAge.String(), RuleText: duration(minMaxQueueAge), Description: "Q, the oldest a queued request may be when a replica takes it and still runs it"},
		{Name: ResponseThresholdSetting, Type: "duration", Default: defaultResponseThreshold.String(), RuleText: fmt.Sprintf("%s, and above %s + 2 × %s + %s + %s", duration(minResponseThreshold), MaxQueueAgeSetting, ClockSkewSetting, ReadBoundSetting, answerMinute), Description: "R, the response threshold of the session export the store account renders"},
		{Name: PageBytesSetting, Type: "bytes", Default: "the stored-read page budget of one source at ENVOY_NOTIFICATIONS's source limit, read at start", RuleText: "positive whole number of bytes, at least that budget", Description: "the byte bound of one stored-read page"},
		{Name: DrainLimitSetting, Type: "duration", Default: defaultDrainLimit.String(), RuleText: duration(minDrainLimit), Description: "how long a stop may take to answer the requests in flight"},
		{Name: bus.SenderMessagesPerMinuteEnvVar, Type: "integer", Default: "unset, no limit", RuleText: fmt.Sprintf("whole number from 0 to %d; 0 or blank is no limit; above %d only beside a burst", bus.MaxSenderMessagesPerMinute, senderbudget.MaxBurst), Description: "the messages each sending session sends a minute"},
		{Name: bus.SenderMessageBurstEnvVar, Type: "integer", Default: "the rate", RuleText: fmt.Sprintf("whole number from 1 to %d, and only beside a rate above 0; unset, the rate must be at most %d", senderbudget.MaxBurst, senderbudget.MaxBurst), Description: "the messages each sending session sends at once"},
		{Name: NotificationsSoftLimitSetting, Type: "bytes", Default: "none", RuleText: bytesRule, Required: "always", Description: "S of ENVOY_NOTIFICATIONS, at which the ordinary writes of envoy_context_records stop"},
		{Name: ReadingAgeSetting, Type: "duration", Default: "none", RuleText: "Go duration such as 2s, above 0", Required: "always", Description: "τ, the oldest reading of ENVOY_NOTIFICATIONS' stored bytes an ordinary write is admitted under"},
		{Name: WriterBytesSetting, Type: "bytes", Default: "none", RuleText: bytesRule, Required: "always", Description: "B_w, the most unreflected bytes the replica's ordinary writes of ENVOY_NOTIFICATIONS hold"},
		{Name: LandingWaitSetting, Type: "duration", Default: defaultLandingWait.String(), RuleText: duration(minLandingWait), Description: "landing_wait, the longest a write waits for a head value's record to land in ENVOY_NOTIFICATIONS before it answers unavailable"},
	}
}

// Values is the program's settings as ReadSettings took them, each row of Settings at its default
// where the environment leaves it unset.
type Values struct {
	// NATSURLs are the store account's servers, each as nats.go dials it.
	NATSURLs []string
	// AnswerCredentialsFile and StoreCredentialsFile name the files holding the two identities'
	// user nkey seeds.
	AnswerCredentialsFile string
	StoreCredentialsFile  string
	// HealthPort is the port of /healthz, /readyz and /metrics.
	HealthPort uint16
	// ContextCap must fit the native mailbox's shared context-header bound.
	ContextCap int
	// ClockSkew is S, ReadBound D, MaxQueueAge Q and ResponseThreshold R, with
	// Q + 2S + D + 1 minute below R.
	ClockSkew         time.Duration
	ReadBound         time.Duration
	MaxQueueAge       time.Duration
	ResponseThreshold time.Duration
	// PageBytes is the byte bound of one stored-read page, or 0 where the setting is unset: Start
	// then takes the page budget of one source at the deployed source limit, which it reads from
	// ENVOY_NOTIFICATIONS.
	PageBytes int64
	// DrainLimit is how long a stop may take.
	DrainLimit time.Duration
	// SenderMessagesPerMinute is each sending session's rate, 0 for no limit, and
	// SenderMessageBurst its burst: 0 with no rate, the rate where the setting is unset.
	SenderMessagesPerMinute int
	SenderMessageBurst      int
	// NotificationsSoftLimit is S of ENVOY_NOTIFICATIONS, NotificationsReadingAge τ and
	// NotificationsWriterBytes B_w, the bounds of the replica's admission of the writes of
	// envoy_context_records (softlimit.Settings).
	NotificationsSoftLimit   uint64
	NotificationsReadingAge  time.Duration
	NotificationsWriterBytes uint64
	// LandingWait is landing_wait.
	LandingWait time.Duration
}

// ReadSettings takes the program's settings from environ, the process environment as os.Environ
// writes it, reading the names Settings lists and no other: a later entry of a name wins over an
// earlier one. A value that does not meet its row's rule, and a required row left unset, is an
// error naming the setting, never a fall back to the default: an operator who wrote a value meant
// it. No error carries a credential.
func ReadSettings(environ []string) (Values, error) {
	listed := map[string]bool{}
	for _, row := range Settings() {
		listed[row.Name] = true
	}
	set := map[string]string{}
	for _, entry := range environ {
		name, value, ok := strings.Cut(entry, "=")
		if ok && listed[name] {
			set[name] = value
		}
	}
	v := Values{
		HealthPort:        defaultHealthPort,
		ClockSkew:         defaultClockSkew,
		ReadBound:         defaultReadBound,
		MaxQueueAge:       defaultMaxQueueAge,
		ResponseThreshold: defaultResponseThreshold,
		DrainLimit:        defaultDrainLimit,
		LandingWait:       defaultLandingWait,
	}
	var err error
	if v.NATSURLs, err = readNATSURLs(set); err != nil {
		return Values{}, err
	}
	for _, file := range []struct {
		name string
		into *string
	}{{AnswerCredentialsFileSetting, &v.AnswerCredentialsFile}, {StoreCredentialsFileSetting, &v.StoreCredentialsFile}} {
		path, ok := set[file.name]
		if !ok {
			return Values{}, fmt.Errorf("%s is required: name the file holding the identity's user nkey seed", file.name)
		}
		if err := checkSeedFile(file.name, path); err != nil {
			return Values{}, err
		}
		*file.into = path
	}
	if raw, ok := set[HealthPortSetting]; ok {
		if v.HealthPort, err = serviceboot.ParsePort(HealthPortSetting, raw); err != nil {
			return Values{}, err
		}
	}
	raw, ok := set[ContextCapSetting]
	if !ok {
		return Values{}, fmt.Errorf("%s is required: the most contexts one session holds at once, from %d to %d", ContextCapSetting, minContextCap, native.SessionContextsMaxIDs)
	}
	if v.ContextCap, err = readWhole(raw); err != nil || v.ContextCap < minContextCap || v.ContextCap > native.SessionContextsMaxIDs {
		return Values{}, fmt.Errorf("invalid %s %q: want a whole number from %d to %d", ContextCapSetting, raw, minContextCap, native.SessionContextsMaxIDs)
	}
	for _, d := range []struct {
		name    string
		minimum time.Duration
		into    *time.Duration
	}{
		{ClockSkewSetting, minClockSkew, &v.ClockSkew},
		{ReadBoundSetting, minReadBound, &v.ReadBound},
		{MaxQueueAgeSetting, minMaxQueueAge, &v.MaxQueueAge},
		{ResponseThresholdSetting, minResponseThreshold, &v.ResponseThreshold},
		{DrainLimitSetting, minDrainLimit, &v.DrainLimit},
		{LandingWaitSetting, minLandingWait, &v.LandingWait},
	} {
		if raw, ok := set[d.name]; ok {
			if *d.into, err = serviceboot.ParseDuration(d.name, raw, d.minimum); err != nil {
				return Values{}, err
			}
		}
	}
	if raw, ok := set[PageBytesSetting]; ok {
		pageBytes, err := readWhole(raw)
		if err != nil || pageBytes < 1 {
			return Values{}, fmt.Errorf("invalid %s %q: want a positive whole number of bytes", PageBytesSetting, raw)
		}
		v.PageBytes = int64(pageBytes)
	}
	if v.SenderMessagesPerMinute, v.SenderMessageBurst, err = readSenderLimit(set); err != nil {
		return Values{}, err
	}
	for _, b := range []struct {
		name, what string
		into       *uint64
	}{
		{NotificationsSoftLimitSetting, "S of ENVOY_NOTIFICATIONS in bytes", &v.NotificationsSoftLimit},
		{WriterBytesSetting, "B_w in bytes", &v.NotificationsWriterBytes},
	} {
		raw, ok := set[b.name]
		if !ok {
			return Values{}, fmt.Errorf("%s is required: %s", b.name, b.what)
		}
		n, err := strconv.ParseUint(raw, 10, 64)
		if err != nil || n == 0 || strings.ContainsFunc(raw, func(r rune) bool { return r < '0' || r > '9' }) {
			return Values{}, fmt.Errorf("invalid %s %q: want a positive whole number of bytes", b.name, raw)
		}
		*b.into = n
	}
	raw, ok = set[ReadingAgeSetting]
	if !ok {
		return Values{}, fmt.Errorf("%s is required: τ, a Go duration above 0", ReadingAgeSetting)
	}
	if v.NotificationsReadingAge, err = serviceboot.ParseDuration(ReadingAgeSetting, raw, minReadingAge); err != nil {
		return Values{}, err
	}
	if err := v.check(); err != nil {
		return Values{}, err
	}
	return v, nil
}

// check holds v to the rules of Settings that need no file read or network dial: the rows'
// bounds, and Q + 2S + D + 1 minute below R. ReadSettings runs it on what it read, and New on the
// Values it is given, so a Values written by hand is held to the table's rules too.
func (v Values) check() error {
	switch {
	case len(v.NATSURLs) == 0:
		return fmt.Errorf("%s names no server", NATSURLsSetting)
	case v.AnswerCredentialsFile == "":
		return fmt.Errorf("%s is required", AnswerCredentialsFileSetting)
	case v.StoreCredentialsFile == "":
		return fmt.Errorf("%s is required", StoreCredentialsFileSetting)
	case v.HealthPort == 0:
		return fmt.Errorf("invalid %s 0: want a port from 1 to 65535", HealthPortSetting)
	case v.ContextCap < minContextCap:
		return fmt.Errorf("invalid %s %d: want at least %d", ContextCapSetting, v.ContextCap, minContextCap)
	case v.ContextCap > native.SessionContextsMaxIDs:
		return fmt.Errorf("invalid %s %d: want at most %d", ContextCapSetting, v.ContextCap, native.SessionContextsMaxIDs)
	case v.PageBytes < 0:
		return fmt.Errorf("invalid %s %d: want a positive whole number of bytes", PageBytesSetting, v.PageBytes)
	case v.SenderMessagesPerMinute < 0 || v.SenderMessagesPerMinute > bus.MaxSenderMessagesPerMinute:
		return fmt.Errorf("invalid %s %d: want 0 to %d", bus.SenderMessagesPerMinuteEnvVar, v.SenderMessagesPerMinute, bus.MaxSenderMessagesPerMinute)
	case v.SenderMessagesPerMinute == 0 && v.SenderMessageBurst != 0:
		return fmt.Errorf("%s is %d, but %s sets no limit", bus.SenderMessageBurstEnvVar, v.SenderMessageBurst, bus.SenderMessagesPerMinuteEnvVar)
	case v.SenderMessagesPerMinute > 0 && v.SenderMessageBurst < 1:
		return fmt.Errorf("invalid %s %d: want at least 1", bus.SenderMessageBurstEnvVar, v.SenderMessageBurst)
	case v.NotificationsSoftLimit == 0:
		return fmt.Errorf("%s is required: S of ENVOY_NOTIFICATIONS in bytes", NotificationsSoftLimitSetting)
	case v.NotificationsWriterBytes == 0:
		return fmt.Errorf("%s is required: B_w in bytes", WriterBytesSetting)
	}
	if err := senderbudget.CheckBurst(v.SenderMessagesPerMinute, v.SenderMessageBurst); err != nil {
		return err
	}
	for _, d := range []struct {
		name           string
		value, minimum time.Duration
	}{
		{ClockSkewSetting, v.ClockSkew, minClockSkew},
		{ReadBoundSetting, v.ReadBound, minReadBound},
		{MaxQueueAgeSetting, v.MaxQueueAge, minMaxQueueAge},
		{ResponseThresholdSetting, v.ResponseThreshold, minResponseThreshold},
		{DrainLimitSetting, v.DrainLimit, minDrainLimit},
		{ReadingAgeSetting, v.NotificationsReadingAge, minReadingAge},
		{LandingWaitSetting, v.LandingWait, minLandingWait},
	} {
		if d.value < d.minimum {
			return fmt.Errorf("invalid %s %s: want at least %s", d.name, d.value, d.minimum)
		}
	}
	if v.ClockSkew >= maxClockSkew {
		return fmt.Errorf("invalid %s %s: want below %s", ClockSkewSetting, v.ClockSkew, maxClockSkew)
	}
	// The age, from the endpoint's receipt, of the answer to a request a replica runs within these
	// bounds: its wait in the queue, judged on two clocks each within S of the servers', its reads,
	// and the minute in which the answer is published or given up. At R or more the session's
	// import has dropped the reply mapping before such an answer is published.
	if age := v.MaxQueueAge + 2*v.ClockSkew + v.ReadBound + answerMinute; age >= v.ResponseThreshold {
		return fmt.Errorf("%s (%s) + 2 × %s (%s) + %s (%s) + %s is %s, which is not below %s (%s): an answer within those bounds could come after the session export's response threshold",
			MaxQueueAgeSetting, v.MaxQueueAge, ClockSkewSetting, v.ClockSkew, ReadBoundSetting, v.ReadBound, answerMinute, age, ResponseThresholdSetting, v.ResponseThreshold)
	}
	return nil
}

// readNATSURLs reads NATSURLsSetting from set: required, and each server URL one nats.go reads as
// written (natsurl.Check) with a NATS scheme, a host and, where it names one, a port from 1 to
// 65535. A refusal names a URL by its position alone, since a URL can carry a credential.
func readNATSURLs(set map[string]string) ([]string, error) {
	raw := set[NATSURLsSetting]
	if strings.TrimSpace(raw) == "" {
		return nil, fmt.Errorf("%s is required: the store account's NATS servers, comma-separated", NATSURLsSetting)
	}
	urls, position, reason := natsurl.Check(strings.Split(raw, ","))
	if reason != "" {
		return nil, fmt.Errorf("%s entry %d: %s", NATSURLsSetting, position, reason)
	}
	if len(urls) == 0 {
		return nil, fmt.Errorf("%s must name at least one server", NATSURLsSetting)
	}
	for i, server := range urls {
		if !strings.Contains(server, "://") {
			server = "nats://" + server
		}
		parsed, err := url.Parse(server)
		if err != nil || parsed.Hostname() == "" {
			return nil, fmt.Errorf("%s entry %d is not a server URL", NATSURLsSetting, i+1)
		}
		switch parsed.Scheme {
		case "nats", "tls", "ws", "wss":
		default:
			return nil, fmt.Errorf("%s entry %d has no NATS scheme (nats, tls, ws or wss)", NATSURLsSetting, i+1)
		}
		if port := parsed.Port(); port != "" {
			if _, err := serviceboot.ParsePort(NATSURLsSetting, port); err != nil {
				return nil, fmt.Errorf("%s entry %d has a port outside 1 to 65535", NATSURLsSetting, i+1)
			}
		}
	}
	return urls, nil
}

// checkSeedFile refuses path, the value of setting name, unless it names a readable file holding
// a user nkey seed, the credential the connection presents. A file that cannot be read is named by
// the setting and the system's reason alone (redact.File), never by its path, which can be where a
// person pasted the seed itself.
func checkSeedFile(name, path string) error {
	if path == "" {
		return fmt.Errorf("%s is set but empty: name the file holding the identity's user nkey seed", name)
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("%s names a file that cannot be read: %w", name, redact.File(err))
	}
	defer clear(contents)
	seed := bytes.TrimSpace(contents)
	switch err := bus.CheckUserSeed(seed); {
	case errors.Is(err, bus.ErrNoSeed):
		return fmt.Errorf("%s names a file that holds no nkey seed", name)
	case err != nil:
		return fmt.Errorf("%s names a file whose nkey seed is not a user's", name)
	}
	return nil
}

// errNotWhole is readWhole's refusal of text that is not decimal digits alone.
var errNotWhole = errors.New("not a whole number")

// readWhole reads raw as decimal digits alone, with no sign, space or other character.
func readWhole(raw string) (int, error) {
	if raw == "" || strings.IndexFunc(raw, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
		return 0, errNotWhole
	}
	return strconv.Atoi(raw)
}

// readSenderLimit reads the sender rate and burst from set as envoy-listener reads the same two
// settings (cmd/listener, parseSenderLimit): each value trimmed and a blank one unset; the rate a
// whole number from 0 to bus.MaxSenderMessagesPerMinute, with 0 or unset no limit; the burst a
// whole number of 1 or more, the rate where it is unset, and refused beside no rate, since it would
// then limit nothing. Values.check then refuses an effective burst above senderbudget.MaxBurst.
func readSenderLimit(set map[string]string) (rate, burst int, err error) {
	rawRate := strings.TrimSpace(set[bus.SenderMessagesPerMinuteEnvVar])
	rawBurst := strings.TrimSpace(set[bus.SenderMessageBurstEnvVar])
	if rawRate != "" {
		parsed, err := strconv.Atoi(rawRate)
		if err != nil || parsed < 0 || parsed > bus.MaxSenderMessagesPerMinute {
			return 0, 0, fmt.Errorf("invalid %s %q: want a whole number of messages a minute from 0 to %d, or unset for no limit",
				bus.SenderMessagesPerMinuteEnvVar, rawRate, bus.MaxSenderMessagesPerMinute)
		}
		rate = parsed
	}
	if rate == 0 {
		if rawBurst != "" {
			return 0, 0, fmt.Errorf("%s is %q, but %s sets no limit: set a rate, or unset the burst",
				bus.SenderMessageBurstEnvVar, rawBurst, bus.SenderMessagesPerMinuteEnvVar)
		}
		return 0, 0, nil
	}
	burst = rate
	if rawBurst != "" {
		parsed, err := strconv.Atoi(rawBurst)
		if err != nil || parsed < 1 {
			return 0, 0, fmt.Errorf("invalid %s %q: want a whole number of messages at once from 1 up, or unset for the rate",
				bus.SenderMessageBurstEnvVar, rawBurst)
		}
		burst = parsed
	}
	return rate, burst, nil
}
