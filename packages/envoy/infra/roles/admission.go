package roles

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleservice/jsstore"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natsurl"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/roleturn"
)

const (
	admissionBound = 30 * time.Second
	dialBound      = 10 * time.Second
)

var errAdmissionBound = fmt.Errorf("it got no complete answer within %s", admissionBound)

type shownAdmission struct {
	ServingGeneration uint64                  `json:"serving_generation"`
	ServingStamp      string                  `json:"serving_stamp"`
	Key               string                  `json:"key"`
	Generation        uint64                  `json:"generation"`
	Revision          uint64                  `json:"revision"`
	PublicationID     string                  `json:"publication_id"`
	PublicationDigest string                  `json:"publication_digest"`
	State             rolelease.SendState     `json:"state"`
	Path              rolelease.AdmissionPath `json:"path"`
	Role              string                  `json:"role"`
	Project           string                  `json:"project"`
	OriginSubject     string                  `json:"origin_subject"`
	StatedSender      string                  `json:"stated_sender"`
	Route             rolelease.SenderRoute   `json:"route"`
	Caller            shownCaller             `json:"caller"`
	CreatedAt         rolelease.RecordTime    `json:"created_at"`
	AnsweredAt        *rolelease.RecordTime   `json:"answered_at"`
	Answer            *shownAnswer            `json:"answer"`
	Action            *shownAction            `json:"action"`
	Copy              *shownCopy              `json:"copy"`
}

type shownCaller struct {
	Kind     rolelease.CallerKind `json:"kind"`
	Identity string               `json:"identity"`
	Session  string               `json:"session"`
}

type shownHolder struct {
	Session string                `json:"session"`
	Process string                `json:"process"`
	State   rolelease.HolderState `json:"state"`
}

type shownAnswer struct {
	Outcome rolelease.Outcome        `json:"outcome"`
	Reason  *rolelease.RefusalReason `json:"reason"`
	Holder  *shownHolder             `json:"holder"`
}

type shownAction struct {
	Kind         rolelease.ActionKind `json:"kind"`
	Target       string               `json:"target"`
	DeliveryMode rolelease.SendMode   `json:"delivery_mode"`
	Holder       *shownHolder         `json:"holder"`
}

type shownCopy struct {
	Stream    string                `json:"stream"`
	StreamID  string                `json:"stream_id"`
	Sequence  uint64                `json:"sequence"`
	StoredAt  rolelease.RecordTime  `json:"stored_at"`
	KeepUntil *rolelease.RecordTime `json:"keep_until"`
	Subject   string                `json:"subject"`
	Present   bool                  `json:"present"`
	Relation  *string               `json:"relation"`
}

func admission(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	sub := ""
	if len(args) > 0 {
		sub = args[0]
	}
	switch sub {
	case "-h", "-help", "--help":
		fmt.Fprint(stderr, usageText)
		return 0
	case "show":
	default:
		fmt.Fprintln(stderr, "envoy-infra roles admission: the subcommand is show")
		fmt.Fprint(stderr, usageText)
		return 2
	}
	const program = "envoy-infra roles admission show"
	flags := flag.NewFlagSet(program, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	session := flags.String("session", "", "the sending session's id")
	publication := flags.String("publication", "", "the publication id of the send")
	servers := flags.String("servers", "", "the hub's NATS URLs, comma-separated")
	tokenFile := flags.String("token-file", "", "the role service's token file")
	usage := func(problem string) int {
		fmt.Fprintf(stderr, "%s: %s\n", program, problem)
		fmt.Fprint(stderr, usageText)
		return 2
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stderr, usageText)
			return 0
		}
		return usage("a flag it does not take, or a value it cannot parse")
	}
	if flags.NArg() > 0 {
		return usage("it takes no words after its flags")
	}
	if !native.ValidNativeSessionID(*session) {
		return usage("--session is required, and is one session id")
	}
	if *publication == "" || len(*publication) > native.RoleServiceTextMaxBytes || !utf8.ValidString(*publication) || strings.ContainsFunc(*publication, unicode.IsControl) {
		return usage(fmt.Sprintf("--publication is required, and is at most %d bytes of text with no control character", native.RoleServiceTextMaxBytes))
	}
	if strings.Contains(*servers, "@") {
		return usage("--servers holds a credential, which the NATS client presents in place of --token-file's")
	}
	urls, position, problem := natsurl.Check(strings.Split(*servers, ","))
	switch {
	case problem != "":
		return usage(fmt.Sprintf("--servers, URL %d: %s", position, problem))
	case len(urls) == 0:
		return usage("--servers is required; it has no default")
	case *tokenFile == "":
		return usage("--token-file is required; it has no default")
	}
	bounded, cancel := context.WithTimeoutCause(ctx, admissionBound, errAdmissionBound)
	defer cancel()
	work, end := context.WithCancelCause(bounded)
	defer end(nil)
	conn, err := openRoleStorage(work, end, urls, *tokenFile)
	var shown shownAdmission
	if err == nil {
		defer conn.Close()
		shown, err = readAdmission(work, conn, *session, *publication)
	}
	if err != nil {
		if cause := context.Cause(work); cause != nil {
			err = cause
		}
		fmt.Fprintf(stderr, "%s: %v\n", program, withoutContents(err))
		return 1
	}
	return printObject(program, "the admission", shown, stdout, stderr)
}

func withoutContents(err error) error {
	var malformed *rolelease.DecodeError
	if errors.As(err, &malformed) {
		return &rolelease.DecodeError{Kind: malformed.Kind, Key: malformed.Key, Err: errors.New("its strict decoder refuses it")}
	}
	return err
}

type boundDialer struct{ ctx context.Context }

func (d boundDialer) Dial(network, address string) (net.Conn, error) {
	conn, err := (&net.Dialer{Timeout: dialBound}).DialContext(d.ctx, network, address)
	if err != nil {
		return nil, err
	}
	context.AfterFunc(d.ctx, func() { _ = conn.Close() })
	return conn, nil
}

func openRoleStorage(ctx context.Context, end context.CancelCauseFunc, urls []string, tokenFile string) (*nats.Conn, error) {
	reader := natscred.ServiceFile(tokenFile, "--token-file")
	if _, err := reader.Read(); err != nil {
		return nil, err
	}
	credential, _ := natscred.RoleStorage(reader)
	conn, err := nats.Connect(strings.Join(urls, ","), credential,
		nats.Name("envoy-infra-roles-admission"), nats.CustomInboxPrefix(natsgrant.RoleStorageInbox),
		nats.NoReconnect(), nats.ReconnectBufSize(-1),
		nats.Timeout(dialBound), nats.SetCustomDialer(boundDialer{ctx}), nats.SkipHostLookup(),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
			if errors.Is(err, nats.ErrPermissionViolation) {
				end(err)
			}
		}))
	if err != nil {
		return nil, fmt.Errorf("connect: %w", natsconn.ConnectionError(err))
	}
	return conn, nil
}

type leaderBucket struct{ *jsstore.Bucket }

func (b leaderBucket) Get(ctx context.Context, key string) (rolelease.Entry, error) {
	leader, err := b.Leader(ctx)
	if err != nil {
		return rolelease.Entry{}, err
	}
	read, err := b.GetFromLeader(ctx, key)
	if err != nil {
		return rolelease.Entry{}, err
	}
	if read.Deleted {
		info, parseErr := rolelease.ParseKey(key)
		if parseErr != nil || info.Kind != rolelease.KindLease {
			return rolelease.Entry{}, fmt.Errorf("%s was deleted, so what it held is unknown", key)
		}
	}
	read.UpTo = max(read.Revision, leader.LastSequence)
	return read, nil
}

func (b leaderBucket) Absent(ctx context.Context, key string) (bool, error) {
	absent, err := b.Bucket.Absent(ctx, key)
	if err != nil || !absent {
		return absent, err
	}
	info, err := rolelease.ParseKey(key)
	if err != nil {
		return false, err
	}
	if info.Kind == rolelease.KindComplete {
		return false, fmt.Errorf("%s is missing, so the generation that %d was copied from is unknown", key, info.Generation)
	}
	return true, nil
}

func servingStamp(ctx context.Context, leases leaderBucket) (rolelease.Stamp, error) {
	read, err := leases.Get(ctx, rolelease.StampKey)
	if err != nil {
		return rolelease.Stamp{}, fmt.Errorf("read the serving stamp: %w", err)
	}
	stamp, err := rolelease.DecodeStamp(rolelease.StampKey, read.Value)
	if err != nil {
		return rolelease.Stamp{}, err
	}
	if stamp.State != rolelease.GenerationServing {
		return rolelease.Stamp{}, fmt.Errorf("the lease bucket is %s to generation %d, so no generation serves", stamp.State, stamp.Generation)
	}
	return stamp, nil
}

func readAdmission(ctx context.Context, conn *nats.Conn, session, publication string) (shownAdmission, error) {
	bucket, err := jsstore.NewBucket(ctx, conn, rolelease.LeaseBucket)
	if err != nil {
		return shownAdmission{}, err
	}
	leases := leaderBucket{bucket}
	stamp, err := servingStamp(ctx, leases)
	if err != nil {
		return shownAdmission{}, err
	}
	identity := rolelease.SendIdentity{
		Sender:        rolelease.VerifiedSender{Caller: rolelease.VerifiedCaller{Kind: rolelease.CallerSession, Identity: session, Session: session}},
		PublicationID: publication, StatedSender: session, At: time.Now(),
	}
	role, found, err := admissionRole(ctx, leases, stamp.Generation, session, publication)
	if err != nil {
		return shownAdmission{}, err
	}
	if !found {
		again, err := servingStamp(ctx, leases)
		if err != nil {
			return shownAdmission{}, err
		}
		if again != stamp {
			return shownAdmission{}, errors.New("the record or the serving generation changed during the read; run the command again")
		}
		return shownAdmission{}, fmt.Errorf("generation %d and the generations it was copied from hold no admission of this session and publication", stamp.Generation)
	}
	lease, err := rolelease.ReadRoleRecord(ctx, leases, stamp.Generation, role)
	if err != nil {
		return shownAdmission{}, err
	}
	lookup, err := rolelease.LookUpSend(ctx, leases, lease, identity)
	switch {
	case err != nil:
		return shownAdmission{}, err
	case lookup.Step == rolelease.LookupNew:
		return shownAdmission{}, fmt.Errorf("no retry is answered from the admission of this session and publication: it lies in a generation before %d and has no first answer within %s, or it was purged during the read", stamp.Generation, rolelease.AnswerWindow)
	case lookup.Step != rolelease.LookupOwn:
		return shownAdmission{}, errors.New("only an imported record holds this publication, and nothing in the store shows that the session's projects reach it")
	}
	if lookup.Record.Send == nil {
		return shownAdmission{}, errors.New("the admission record is not a send record")
	}
	record := *lookup.Record.Send
	if record.Role != role {
		return shownAdmission{}, errors.New("the record or the serving generation changed during the read; run the command again")
	}
	info, err := rolelease.ParseKey(lookup.Key)
	if err != nil {
		return shownAdmission{}, err
	}
	digest, err := rolelease.RecordDigest(record)
	if err != nil {
		return shownAdmission{}, err
	}
	stored, err := recordedCopy(ctx, conn, record, digest)
	if err != nil {
		return shownAdmission{}, err
	}
	current, err := leases.Get(ctx, lookup.Key)
	if err != nil {
		return shownAdmission{}, err
	}
	again, err := servingStamp(ctx, leases)
	if err != nil {
		return shownAdmission{}, err
	}
	if current.Revision != lookup.Read.Revision || again != stamp {
		return shownAdmission{}, errors.New("the record or the serving generation changed during the read; run the command again")
	}
	if record.StagedBy != "" || record.StageDebt {
		held, err := rolelease.ReadRoleRecord(ctx, leases, info.Generation, record.Role)
		if err != nil {
			return shownAdmission{}, err
		}
		if !rolelease.ImportRecordEffective(held, record) {
			return shownAdmission{}, errors.New("the record or the serving generation changed during the read; run the command again")
		}
	}
	shown := shownAdmission{
		ServingGeneration: stamp.Generation, ServingStamp: stamp.String(),
		Key: lookup.Key, Generation: info.Generation, Revision: lookup.Read.Revision,
		PublicationID: record.PublicationID, PublicationDigest: digest.String(), State: record.State, Path: record.Path,
		Role: record.Role, Project: record.Project, OriginSubject: record.OriginSubject, StatedSender: record.StatedSender, Route: record.Route,
		Caller:    shownCaller{Kind: record.Caller.Kind, Identity: record.Caller.Identity, Session: record.Caller.Session},
		CreatedAt: rolelease.RecordTime(record.CreatedAt), AnsweredAt: recordTime(record.AnsweredAt), Copy: stored,
	}
	if answer := record.Answer; answer != nil {
		shown.Answer = &shownAnswer{Outcome: answer.Outcome, Holder: holderOf(answer.Holder)}
		if answer.Reason != "" {
			shown.Answer.Reason = &answer.Reason
		}
	}
	if action := record.Action; action != nil {
		shown.Action = &shownAction{Kind: action.Kind, Target: action.Target, DeliveryMode: action.Mode, Holder: holderOf(action.Holder)}
	}
	return shown, nil
}

func admissionRole(ctx context.Context, leases leaderBucket, generation uint64, session, publication string) (string, bool, error) {
	caller := rolelease.SendingCaller{Kind: rolelease.CallerSession, Identity: session, Session: session}
	for _, idHash := range []string{rolelease.SendKeyHash(caller, publication), rolelease.ImportedKeyHash(publication)} {
		role, found, err := roleInChain(ctx, leases, generation, idHash)
		if err != nil || found {
			return role, found, err
		}
	}
	return "", false, nil
}

func roleInChain(ctx context.Context, leases leaderBucket, generation uint64, idHash string) (string, bool, error) {
	for g := generation; g > 0; {
		key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindAdmission, Generation: g, IDHash: idHash})
		if err != nil {
			return "", false, err
		}
		read, ok, err := leaderEntry(ctx, leases, key)
		if err != nil {
			return "", false, err
		}
		if ok {
			record, err := rolelease.DecodeAdmissionRecord(key, read.Value)
			if err != nil {
				return "", false, err
			}
			if send := record.Send; send != nil {
				if send.StagedBy == "" && !send.StageDebt {
					return send.Role, true, nil
				}
				held, err := rolelease.ReadRoleRecord(ctx, leases, g, send.Role)
				if err != nil {
					return "", false, err
				}
				if rolelease.ImportRecordEffective(held, *send) {
					return send.Role, true, nil
				}
			}
		}
		completeKey, err := rolelease.CompleteKey(g)
		if err != nil {
			return "", false, err
		}
		link, ok, err := leaderEntry(ctx, leases, completeKey)
		if err != nil {
			return "", false, err
		}
		if !ok {
			return "", false, nil
		}
		complete, err := rolelease.DecodeComplete(completeKey, link.Value)
		if err != nil {
			return "", false, err
		}
		g = complete.From
	}
	return "", false, nil
}

func leaderEntry(ctx context.Context, leases leaderBucket, key string) (rolelease.Entry, bool, error) {
	read, err := leases.Get(ctx, key)
	switch {
	case err == nil:
		return read, !read.Deleted, nil
	case !errors.Is(err, rolelease.ErrNotFound):
		return rolelease.Entry{}, false, err
	}
	absent, err := leases.Absent(ctx, key)
	switch {
	case err != nil:
		return rolelease.Entry{}, false, err
	case absent:
		return rolelease.Entry{}, false, nil
	}
	read, err = leases.Get(ctx, key)
	if err != nil {
		return rolelease.Entry{}, false, err
	}
	return read, !read.Deleted, nil
}

func recordTime(t time.Time) *rolelease.RecordTime {
	if t.IsZero() {
		return nil
	}
	return new(rolelease.RecordTime(t))
}

func holderOf(holder *rolelease.HolderSnapshot) *shownHolder {
	if holder == nil {
		return nil
	}
	return &shownHolder{Session: holder.Session, Process: holder.Process, State: holder.State}
}

type copyPlace struct{ stream, subject string }

func copyPlaces(record rolelease.SendRecord) ([]copyPlace, error) {
	var places []copyPlace
	if record.Action != nil {
		places = append(places, copyPlace{bus.Stream, record.Action.Target})
	}
	if record.Action == nil || record.Converted {
		claim, err := contracts.RoleClaimOf(record.Role)
		if err != nil {
			return nil, err
		}
		subject, err := native.RoleMailboxSubject(record.Project, claim.Role)
		if err != nil {
			return nil, err
		}
		places = append(places, copyPlace{native.MailboxStream, subject})
	}
	return places, nil
}

func recordedCopy(ctx context.Context, conn *nats.Conn, record rolelease.SendRecord, digest native.PublicationDigest) (*shownCopy, error) {
	if record.Retired != nil {
		return nil, errors.New("the record's copy was retired to a canonical copy, which this command does not read")
	}
	if record.Copy == nil {
		return nil, nil
	}
	places, err := copyPlaces(record)
	if err != nil {
		return nil, err
	}
	for _, place := range places {
		mailbox, err := jsstore.NewMailbox(ctx, conn, place.stream)
		if err != nil {
			return nil, err
		}
		info, err := mailbox.Info(ctx)
		if err != nil {
			return nil, err
		}
		if info.StreamID != record.Copy.StreamID {
			continue
		}
		shown := &shownCopy{
			Stream: place.stream, StreamID: info.StreamID, Sequence: record.Copy.Sequence, StoredAt: rolelease.RecordTime(record.Copy.StoredAt),
			KeepUntil: recordTime(record.Copy.KeepUntil), Subject: place.subject,
		}
		stored, err := mailbox.Get(ctx, record.Copy.Sequence)
		if errors.Is(err, rolelease.ErrNotFound) {
			return shown, nil
		}
		if err != nil {
			return nil, err
		}
		relation, err := relationOf(ctx, mailbox, place, record, digest, stored)
		if err != nil {
			return nil, err
		}
		shown.Present, shown.Relation = true, &relation
		return shown, nil
	}
	return nil, fmt.Errorf("%w: no stream that can hold the record's copy has the identity that the record names", rolelease.ErrCopyUnverified)
}

func relationOf(ctx context.Context, mailbox *jsstore.Mailbox, place copyPlace, record rolelease.SendRecord, digest native.PublicationDigest, stored rolelease.MailboxCopy) (string, error) {
	named := record.Copy
	if stored.StreamID != named.StreamID || stored.Subject != place.subject || !stored.StoredAt.Equal(named.StoredAt) {
		return "", fmt.Errorf("%w: the message at %s:%d has another subject, time or stream identity", rolelease.ErrCopyUnverified, place.stream, named.Sequence)
	}
	if stored.Digest == digest && (place.stream == bus.Stream || stored.MsgID == native.RoleCopyMsgIDPrefix+digest.String()) {
		return "own", nil
	}
	unproved := fmt.Errorf("%w: the message at %s:%d is another publication's, and no binding of this one names it", rolelease.ErrCopyUnverified, place.stream, named.Sequence)
	if place.stream != bus.Stream {
		return "", unproved
	}
	bound, err := mailbox.Last(ctx, roleturn.BindingSubject(digest.String()))
	if errors.Is(err, rolelease.ErrNotFound) {
		return "", unproved
	}
	if err != nil {
		return "", err
	}
	binding, err := rolelease.DecodeFenceBinding(bound.Body)
	if err != nil {
		return "", err
	}
	if c := binding.Copy; binding.Digest != digest.String() || c == nil || c.StreamID != named.StreamID || c.Sequence != named.Sequence ||
		!c.StoredAt.Equal(named.StoredAt) || !c.KeepUntil.Equal(named.KeepUntil) {
		return "", unproved
	}
	return string(binding.Kind), nil
}
