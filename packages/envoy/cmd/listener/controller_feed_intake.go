package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/natsgrant"
)

const controllerFeedProofOrigin = "https://controller-feed-receipt.invalid"
const controllerFeedProofMaxBytes = 64 << 10

// The shared listener answers an intake accepted once it stored the receipt, full once it verified
// the proof and the receipt store refused the receipt at its limit, absent once it verified the
// proof and found no receipt store, and refused otherwise. A listener released before the full or
// absent answer reads it as refused.
const (
	controllerFeedIntakeAccepted = "accepted"
	controllerFeedIntakeFull     = "full"
	controllerFeedIntakeAbsent   = "absent"
	controllerFeedIntakeRefused  = "refused"
)

var errControllerFeedIntakeRefused = errors.New("the shared listener did not record the controller feed receipt")

var errControllerFeedIntakeFull = fmt.Errorf("the shared listener verified the controller feed receipt and could not store it: %w", bus.ErrControllerFeedReceiptsFull)

var errControllerFeedIntakeAbsent = fmt.Errorf("the shared listener verified the controller feed receipt and has no receipt store: %w", nats.ErrStreamNotFound)

type controllerFeedProof struct {
	Authorization string `json:"authorization"`
	DPoP          string `json:"proof"`
	FrameDigest   string `json:"digest"`
}

func parseControllerFeedProof(body []byte) (controllerFeedProof, bool) {
	var proof controllerFeedProof
	if len(body) > controllerFeedProofMaxBytes {
		return proof, false
	}
	data, signed := strings.CutPrefix(string(body), bus.ControllerFeedSignedReplyPrefix)
	if !signed || json.Unmarshal([]byte(data), &proof) != nil {
		return proof, false
	}
	return proof, proof.presented()
}

func (p controllerFeedProof) presented() bool {
	return len(p.FrameDigest) == 64 && strings.HasPrefix(p.Authorization, "DPoP ") && p.DPoP != ""
}

type controllerFeedIntake struct {
	bus.ControllerFeedReceipt
	controllerFeedProof
}

func (intake controllerFeedIntake) proofTarget(machine string) string {
	segment := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	return controllerFeedProofOrigin + "/v1/" + segment(machine) + "/" + segment(intake.Recipient) + "/" +
		segment(intake.StreamID) + "/" + strconv.FormatUint(intake.Sequence, 10) + "/" + intake.FrameDigest
}

func sendControllerFeedIntake(ctx context.Context, client *bus.Client, project, machine string, intake controllerFeedIntake) error {
	answer := bus.ControllerFeedIntakeAnswerPrefix + machine + "." + rand.Text()
	conn := client.Connection()
	replies, err := conn.SubscribeSync(answer)
	if err != nil {
		return err
	}
	defer replies.Unsubscribe()
	body, err := json.Marshal(intake)
	if err != nil {
		return err
	}
	subject := bus.ControllerFeedIntakePrefix + project + "." + machine
	if err := conn.PublishRequest(subject, answer, body); err != nil {
		return err
	}
	reply, err := replies.NextMsgWithContext(ctx)
	if err != nil {
		return err
	}
	switch string(reply.Data) {
	case controllerFeedIntakeAccepted:
		return nil
	case controllerFeedIntakeFull:
		return errControllerFeedIntakeFull
	case controllerFeedIntakeAbsent:
		return errControllerFeedIntakeAbsent
	}
	return errControllerFeedIntakeRefused
}

func serveControllerFeedIntake(ctx context.Context, client *bus.Client, verifier *ciphertoken.Verifier,
	registry *store.Registry, sessions *session.SessionRegistry) (*nats.Subscription, error) {
	return client.SubscribeCore(bus.ControllerFeedIntakePrefix+"*.*", func(message *nats.Msg) {
		project, machine, ok := strings.Cut(strings.TrimPrefix(message.Subject, bus.ControllerFeedIntakePrefix), ".")
		if !ok || !natsgrant.SessionToken(project) || !natsgrant.SessionToken(machine) {
			return
		}
		answerID, ok := strings.CutPrefix(message.Reply, bus.ControllerFeedIntakeAnswerPrefix+machine+".")
		if !ok || !bus.FirstHandlingToken(answerID) || ctx.Err() != nil {
			return
		}
		answer := controllerFeedIntakeRefused
		var intake controllerFeedIntake
		if len(message.Data) <= controllerFeedProofMaxBytes && json.Unmarshal(message.Data, &intake) == nil && intake.presented() {
			request, cancel := context.WithTimeout(ctx, relayReceiptPublishBound)
			answer = answerControllerFeedIntake(request, client, verifier, registry, sessions, project, machine, intake)
			cancel()
		}
		_ = message.Respond([]byte(answer))
	}, bus.ControllerFeedIntakeQueue)
}

func answerControllerFeedIntake(ctx context.Context, client *bus.Client, verifier *ciphertoken.Verifier,
	registry *store.Registry, sessions *session.SessionRegistry, project, machine string, intake controllerFeedIntake) string {
	if !natsgrant.SessionToken(intake.Recipient) || intake.StreamID == "" || len(intake.StreamID) > 128 || intake.Sequence == 0 {
		return controllerFeedIntakeRefused
	}
	digest := intake.FrameDigest
	if len(digest) != 64 || strings.ContainsAny(digest, "/?#%") {
		return controllerFeedIntakeRefused
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, intake.proofTarget(machine), nil)
	if err != nil {
		return controllerFeedIntakeRefused
	}
	request.Header.Set("Authorization", intake.Authorization)
	request.Header.Set("DPoP", intake.DPoP)
	request.RemoteAddr = machine
	verified, err := verifier.VerifyHeld(ctx, request)
	caller := verified.Caller
	if err != nil || caller.Session != intake.Recipient || caller.ReadOnly ||
		(caller.ProjectScope != ciphertoken.ProjectScopeNamed && caller.ProjectScope != ciphertoken.ProjectScopePerson) ||
		!slices.Contains(caller.Projects, project) {
		return controllerFeedIntakeRefused
	}
	registered, ok, err := sessions.StoredByWriter(ctx, intake.Recipient)
	if err != nil || !ok || registered.SessionID != intake.Recipient || !registered.SelfSubscribed ||
		bus.ListenerSpelling(registered.MachineID) != machine || !slices.Contains(registered.Projects, project) {
		return controllerFeedIntakeRefused
	}
	streamID, err := client.StreamID(ctx)
	if err != nil || streamID != intake.StreamID {
		return controllerFeedIntakeRefused
	}
	stored, _, err := bus.BoundedOnConnection(ctx, client, func() (*nats.RawStreamMsg, error) {
		return client.JS().GetMsg(bus.Stream, intake.Sequence, nats.Context(ctx))
	})
	if err != nil || stored.Sequence != intake.Sequence || !sessionCopySubject(stored.Subject, intake.Recipient) {
		return controllerFeedIntakeRefused
	}
	feed, ok := witnessedControllerFeed(stored.Data, digest)
	if !ok || feed.Project != project {
		return controllerFeedIntakeRefused
	}
	claim, err := registry.RoleClaimFromLeader(ctx, feed.Role)
	if err != nil || claim.HolderSessionID != intake.Recipient {
		return controllerFeedIntakeRefused
	}
	if _, _, err := verifier.Recheck(ctx, request, verified); err != nil {
		return controllerFeedIntakeRefused
	}
	err = client.StoreControllerFeedReceipt(ctx, feed, intake.ControllerFeedReceipt)
	switch {
	case err == nil:
		return controllerFeedIntakeAccepted
	case errors.Is(err, bus.ErrControllerFeedReceiptsFull):
		return controllerFeedIntakeFull
	case errors.Is(err, nats.ErrStreamNotFound):
		return controllerFeedIntakeAbsent
	}
	return controllerFeedIntakeRefused
}

func witnessedControllerFeed(stored []byte, digest string) (bus.ControllerFeedID, bool) {
	var item contracts.Envelope
	if json.Unmarshal(stored, &item) != nil {
		return bus.ControllerFeedID{}, false
	}
	if fmt.Sprintf("%x", sha256.Sum256(stored)) == digest {
		return bus.ControllerFeedOf(item)
	}
	manifest, feed, err := contracts.DispatchControllerFeedManifest(item)
	if err != nil || !feed {
		return bus.ControllerFeedID{}, false
	}
	data, err := json.Marshal(manifest)
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != digest {
		return bus.ControllerFeedID{}, false
	}
	return bus.ControllerFeedOf(manifest)
}
