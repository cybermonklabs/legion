// packages/envoy/internal/cipher/proxy/way/sign.go
// The sign row's code: a stored AWS key pair, whose value is no string a header carries but a key
// the call itself is signed with. The command signs with the grant's placeholder key id and
// placeholder secret key; this file takes that signature off, puts the real session token in
// place of the placeholder one, and signs the request again with the real key - AWS Signature
// Version 4, through the official AWS SDK for Go signer - so what leaves the broker is a
// signature the service accepts and what the command holds is a key that signs nothing
// anywhere.
//
// This path is outside the Lean model, which covers the header swap alone: the model's Rewrite
// swaps a placeholder for a value in the headers a kind names, and no signature is a
// substitution of that shape. What is inside the model is the decision that lets this path run.
// The proxy takes that decision before Inject, on the request as it came, so the bound host, the
// TLS name, the Host header, the kind's and the profile's allow lists and the refusal of a request
// that already carries the real value hold here exactly as they hold for a header swap; this file
// adds the signature, and the removal of Cipher-Repository the swap would have made, and nothing
// else.
package way

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/slot"
)

// CodeAWSSignature is the code of an AWS call the airlock will not sign again (signAWS).
const CodeAWSSignature = "AWS_SIGNATURE_REFUSED"

// The two signature schemes an Authorization header of an AWS call opens with: Signature
// Version 4, which this file signs again, and Signature Version 4a, which it refuses. 4a signs
// with an ECDSA key derived from the secret key and covers several regions at once, so signing
// it again is neither the same algorithm nor the same scope as the pair the broker holds.
const (
	sigV4Scheme  = "AWS4-HMAC-SHA256"
	SigV4aScheme = "AWS4-ECDSA-P256-SHA256"
)

// The two X-Amz-Content-Sha256 values of a chunk-signed upload, which this file refuses: the
// body is aws-chunked and every chunk carries a signature chained from the seed signature in
// the header, so a new header signature would leave every chunk signed by the placeholder key.
const (
	streamingPayload        = "STREAMING-AWS4-HMAC-SHA256-PAYLOAD"
	streamingPayloadTrailer = "STREAMING-AWS4-HMAC-SHA256-PAYLOAD-TRAILER"
)

// signerHeaders are the headers signAWS deletes before it signs and the signer writes back: the
// Authorization header that carries the signature, the date and the session token. The leftover
// scan this row answers (Out.Scan) leaves them out for the same reason: the signer wrote them, not
// the command.
var signerHeaders = [...]string{"Authorization", "X-Amz-Date", "X-Amz-Security-Token"}

// maxHashedBody is how much of a body the proxy reads to hash when no header carries the
// payload hash. 64 MiB: the calls that send no hash header are the small ones - STS, and the
// JSON and query APIs - while S3's own clients, which send the large bodies, carry the hash,
// UNSIGNED-PAYLOAD or STREAMING-UNSIGNED-PAYLOAD-TRAILER in a header and stream through
// untouched. A larger body with no hash header is refused rather than half-read, since a
// signature over a truncated body is a signature over something other than what is sent.
const maxHashedBody = 64 << 20

// hashedBodyBudget is how many such bytes the whole proxy holds at once. One body is held from
// the read until the upstream round trip ends, since it is what r.Body serves upstream, and
// nothing else bounds how many requests with no hash header run at once: sixteen of the
// largest of them is the whole 1 GiB the container has, and the pod is killed. 256 MiB is four
// of that largest size, which is as much of the container as this proxy will ever hold in
// bodies; a request past it waits for room rather than being refused, because a call that
// waits a moment is one the command still makes.
const hashedBodyBudget = 256 << 20

// connectionHeaders belong to the connection the command opened to this proxy and not to the
// service: httputil.ReverseProxy drops them from what it sends, so a signature that covered
// them would cover headers the service never sees.
var connectionHeaders = []string{
	"Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Proxy-Connection",
	"Te", "Trailer", "Upgrade",
}

// sign is the sign row's code. hashBudget is the bytes of AWS body the proxy may hold at once to
// hash: one semaphore for the whole table, because what it bounds is the pod's memory, which every
// connection shares.
type sign struct {
	hashBudget *semaphore.Weighted
}

// newSign is the sign row's code with a budget of hashBudget bytes of body held at once to hash;
// zero or less is hashedBodyBudget. A test sets a small one and drives two requests at it, rather
// than sending the hundreds of megabytes the real budget takes to fill.
func newSign(hashBudget int64) Code {
	if hashBudget <= 0 {
		hashBudget = hashedBodyBudget
	}
	return &sign{hashBudget: semaphore.NewWeighted(hashBudget)}
}

// Claims claims nothing: the request is handled for the slot the proxy chose.
func (*sign) Claims(c *Call) (string, bool) { return c.Slot, false }

// Admit admits every request: signing reads nothing before the grant's values.
func (*sign) Admit(*Call) *Refusal { return nil }

// Inject removes Cipher-Repository, as the swap would, so that header never reaches the service
// and the signature never covers it, and signs the request again with the grant's real key. The
// body signAWS read to hash it is what the request serves upstream, so the budget it is held
// against is given back when the round trip has ended (Out.Release) and not when the signature
// was made. The leftover scan reads the headers the command sent, less the three the signer wrote.
func (s *sign) Inject(ctx context.Context, c *Call) (Out, *Refusal) {
	c.Request.Header.Del(proxyrules.CipherRepositoryHeader)
	signed, signedQuery, release, why := s.signAWS(ctx, c.Request, c.Authority, c.Placeholders, c.Secret.Slots, c.Now)
	if why != "" {
		// A refusal gave back whatever of the hashing budget it took, so there is no release.
		return Out{}, &Refusal{Status: http.StatusForbidden, Code: CodeAWSSignature, Reason: why}
	}
	scan := c.Sent.Clone()
	for _, name := range signerHeaders {
		scan.Del(name)
	}
	return Out{Header: signed, RawQuery: signedQuery, Release: release, Scan: scan}, nil
}

// signAWS answers the headers and the query the request goes upstream with, signed with the
// grant's real key, or the reason the airlock will not sign it. A request with no payload-hash
// header has its body read to hash it, and r.Body is replaced by what was read.
//
// On that success it answers a release of the byte budget a read body is held against, which
// the caller defers: the bytes are held until the upstream round trip ends, not until the hash
// is made, because they are what r.Body serves upstream. A refusal gives whatever it took back
// here and answers no release, so a refusal added after the acquire below cannot leave the
// budget held for the life of the pod.
//
// host is the Host the request leaves with, which is the host the signature covers; its
// placeholders are the grant's three slots and values the real key behind them; now is the clock
// it is signed by, read at the signature itself, after any wait for the hashing budget and any
// read of the body: a call that waited or uploaded slowly is signed with the time it leaves, and
// AWS refuses an X-Amz-Date more than 15 minutes from its own.
func (s *sign) signAWS(ctx context.Context, r *http.Request, host string, placeholders, values map[string]string, now func() time.Time) (http.Header, string, func(), string) {
	keyID, secretKey := values[slot.AWSAccessKeyID], values[slot.AWSSecretAccessKey]
	if keyID == "" || secretKey == "" {
		return nil, "", nil, "the broker released no AWS key id and secret key for this name, so there is no key to sign this request with"
	}
	authorization := r.Header.Get("Authorization")
	query := r.URL.Query()
	switch {
	case query.Has("X-Amz-Signature") || query.Has("X-Amz-Credential") || authorization == "":
		return nil, "", nil, "refusing a presigned URL: a presigned request carries its credential and its signature in the query, and the airlock signs a request as it leaves rather than minting a URL somebody else can replay; sign the request with an Authorization header instead"
	case strings.HasPrefix(authorization, SigV4aScheme):
		return nil, "", nil, "refusing Signature Version 4a (" + SigV4aScheme + "): the airlock signs again with Signature Version 4 alone"
	}
	rest, isV4 := strings.CutPrefix(authorization, sigV4Scheme+" ")
	if !isV4 {
		return nil, "", nil, "refusing an Authorization that is no " + sigV4Scheme + " credential"
	}
	_, credential, named := strings.Cut(rest, "Credential=")
	if !named {
		return nil, "", nil, "refusing a " + sigV4Scheme + " Authorization that names no Credential"
	}
	credential, _, _ = strings.Cut(credential, ",")
	// KEY/date/region/service/aws4_request: the key id the command signed with, and the scope
	// it signed in, which the new signature is made in too - the region and the service are
	// the command's own choice of endpoint and the broker reads them rather than guessing.
	scope := strings.Split(credential, "/")
	if len(scope) != 5 {
		return nil, "", nil, "refusing a Credential that is no KEY/date/region/service/aws4_request scope"
	}
	if scope[0] != placeholders[slot.AWSAccessKeyID] {
		return nil, "", nil, "refusing a request signed with another key id: the Credential of this request does not name this grant's placeholder key id"
	}
	region, service := scope[2], scope[3]
	sessionPlaceholder, hasSession := placeholders[slot.AWSSessionToken]
	if hasSession {
		if r.Header.Get("X-Amz-Security-Token") != sessionPlaceholder {
			return nil, "", nil, "refusing a request whose X-Amz-Security-Token is not this grant's placeholder: this key pair has a session token, and the call must carry the placeholder the command was given"
		}
		if values[slot.AWSSessionToken] == "" {
			return nil, "", nil, "the broker released no AWS session token for this name, whose placeholder this request carries"
		}
	}

	payload := r.Header.Get("X-Amz-Content-Sha256")
	// release gives back whatever of the budget this request took, and is the answer of the
	// success path alone. A request that carries its own hash, and one refused before the
	// read, hold no body and so take none of it.
	release := func() {}
	switch payload {
	case streamingPayload, streamingPayloadTrailer:
		return nil, "", nil, "refusing a chunk-signed upload (X-Amz-Content-Sha256: " + payload + "): every chunk of such a body carries a signature chained from the one in the header, so signing again would mean rewriting the whole body"
	case "":
		// What a request takes from the budget is what it may hold: its own length when it
		// says one this path would read, and the whole of maxHashedBody when it says none or
		// says more than that. The calls that carry no hash header are the small ones - STS,
		// the JSON and query APIs - so each takes its own few kilobytes and hundreds of them
		// are under the budget at once, where one weight for all of them would hold four.
		weight := int64(maxHashedBody)
		if 0 <= r.ContentLength && r.ContentLength <= maxHashedBody {
			weight = r.ContentLength
		}
		if err := s.hashBudget.Acquire(ctx, weight); err != nil {
			return nil, "", nil, "this request waited for room in the airlock's budget for the bodies it hashes and ended before there was room: " + err.Error() + "; a call that carries its own X-Amz-Content-Sha256 needs no room in that budget at all"
		}
		release = func() { s.hashBudget.Release(weight) }
		body, err := io.ReadAll(io.LimitReader(r.Body, maxHashedBody+1))
		if err != nil {
			release()
			return nil, "", nil, "reading this request's body to hash it: " + err.Error()
		}
		if len(body) > maxHashedBody {
			release()
			return nil, "", nil, fmt.Sprintf("refusing a body of more than %d bytes that carries no X-Amz-Content-Sha256: the airlock reads a body only to hash it, and an upload this large has to carry its own hash header", maxHashedBody)
		}
		sum := sha256.Sum256(body)
		payload = hex.EncodeToString(sum[:])
		r.Body = io.NopCloser(bytes.NewReader(body))
	}

	// The signature has to cover exactly the headers the service receives, so what is signed is
	// a request built from what will be sent: the command's own headers, without the ones this
	// connection owns and without the two the signer writes itself.
	header := r.Header.Clone()
	for _, name := range connectionHeaders {
		header.Del(name)
	}
	// And every header the command's own Connection header names, which net/http drops with
	// it for the same reason.
	for _, value := range r.Header.Values("Connection") {
		for _, named := range strings.Split(value, ",") {
			if named = strings.TrimSpace(named); named != "" {
				header.Del(named)
			}
		}
	}
	for _, name := range signerHeaders {
		header.Del(name)
	}
	signed := &http.Request{
		Method:        r.Method,
		URL:           &url.URL{Scheme: "https", Host: host, Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: r.URL.RawQuery},
		Host:          host,
		Header:        header,
		ContentLength: r.ContentLength,
	}
	credentials := aws.Credentials{AccessKeyID: keyID, SecretAccessKey: secretKey, SessionToken: values[slot.AWSSessionToken]}
	signer := v4.NewSigner(func(o *v4.SignerOptions) {
		// S3 canonicalizes the path as the client wrote it, where every other service escapes
		// it a second time. It is the one difference between S3's canonical request and the
		// rest, and the signer carries it as this switch.
		o.DisableURIPathEscaping = service == "s3"
	})
	if err := signer.SignHTTP(ctx, credentials, signed, payload, service, region, now().UTC()); err != nil {
		release()
		return nil, "", nil, "signing this request again with the real key: " + err.Error()
	}
	// The signer writes the canonical query - sorted, and each value encoded one way - back
	// into the request it signed, so that is the query this request leaves with: the signature
	// covers it and not the order the command happened to write its parameters in.
	return header, signed.URL.RawQuery, release, ""
}
