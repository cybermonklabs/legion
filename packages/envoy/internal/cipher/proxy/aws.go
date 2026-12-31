package proxy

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

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"

	"github.com/cybermonklabs/legion/packages/envoy/hopheader"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
)

// The two signature schemes an Authorization header of an AWS call opens with: Signature
// Version 4, which this file signs again, and Signature Version 4a, which it refuses. 4a signs
// with an ECDSA key derived from the secret key and covers several regions at once, so signing
// it again is neither the same algorithm nor the same scope as the pair the broker holds.
const (
	sigV4Scheme  = "AWS4-HMAC-SHA256"
	sigV4aScheme = "AWS4-ECDSA-P256-SHA256"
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
// scan in bound.go leaves them out for the same reason: the signer wrote them, not the command.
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

// awsSigning is what a signature of a request is made of but the key: the region and the service
// of its Credential scope, the payload hash the signature covers, and whether the request carries
// the grant's session token placeholder, so that the key it is signed with must have a session
// token too.
type awsSigning struct {
	region, service, payload string
	sessionRequired          bool
}

// The refusals of a key that cannot sign: prepareAWSSigning's, of the key the request started
// with, and signAWS's, of the key the read after the body released.
const (
	awsMissingKeys    = "the broker released no AWS key id and secret key for this name, so there is no key to sign this request with"
	awsMissingSession = "the broker released no AWS session token for this name, whose placeholder this request carries"
)

// prepareAWSSigning checks a request the airlock is to sign again with the grant's real key, and
// answers what its signature is made of, or the reason the airlock will not sign it. A request
// with no payload-hash header has its body read to hash it, and r.Body is replaced by what was
// read; the key itself is not used, so the caller signs (signAWS) with the key a read of the
// grant after that body releases (serveBound's afterBody).
//
// On that success it answers a release of the byte budget a read body is held against, which
// the caller defers: the bytes are held until the upstream round trip ends, not until the hash
// is made, because they are what r.Body serves upstream. A refusal gives whatever it took back
// here and answers no release, so a refusal added after the acquire below cannot leave the
// budget held for the life of the pod.
//
// placeholders are the grant's three slots, and values the real key the request started with,
// which must hold a key id and a secret key, and a session token where the request carries its
// placeholder.
func (s *Server) prepareAWSSigning(ctx context.Context, r *http.Request, placeholders, values map[string]string) (awsSigning, func(), string) {
	keyID, secretKey := values[requests.SlotAWSAccessKeyID], values[requests.SlotAWSSecretAccessKey]
	if keyID == "" || secretKey == "" {
		return awsSigning{}, nil, awsMissingKeys
	}
	authorization := r.Header.Get("Authorization")
	query := r.URL.Query()
	switch {
	case query.Has("X-Amz-Signature") || query.Has("X-Amz-Credential") || authorization == "":
		return awsSigning{}, nil, "refusing a presigned URL: a presigned request carries its credential and its signature in the query, and the airlock signs a request as it leaves rather than minting a URL somebody else can replay; sign the request with an Authorization header instead"
	case strings.HasPrefix(authorization, sigV4aScheme):
		return awsSigning{}, nil, "refusing Signature Version 4a (" + sigV4aScheme + "): the airlock signs again with Signature Version 4 alone"
	}
	rest, isV4 := strings.CutPrefix(authorization, sigV4Scheme+" ")
	if !isV4 {
		return awsSigning{}, nil, "refusing an Authorization that is no " + sigV4Scheme + " credential"
	}
	_, credential, named := strings.Cut(rest, "Credential=")
	if !named {
		return awsSigning{}, nil, "refusing a " + sigV4Scheme + " Authorization that names no Credential"
	}
	credential, _, _ = strings.Cut(credential, ",")
	scope := strings.Split(credential, "/")
	if len(scope) != 5 {
		return awsSigning{}, nil, "refusing a Credential that is no KEY/date/region/service/aws4_request scope"
	}
	if scope[0] != placeholders[requests.SlotAWSAccessKeyID] {
		return awsSigning{}, nil, "refusing a request signed with another key id: the Credential of this request does not name this grant's placeholder key id"
	}
	region, service := scope[2], scope[3]
	sessionPlaceholder, hasSession := placeholders[requests.SlotAWSSessionToken]
	if hasSession {
		if r.Header.Get("X-Amz-Security-Token") != sessionPlaceholder {
			return awsSigning{}, nil, "refusing a request whose X-Amz-Security-Token is not this grant's placeholder: this key pair has a session token, and the call must carry the placeholder the command was given"
		}
		if values[requests.SlotAWSSessionToken] == "" {
			return awsSigning{}, nil, awsMissingSession
		}
	}

	payload := r.Header.Get("X-Amz-Content-Sha256")
	release := func() {}
	switch payload {
	case streamingPayload, streamingPayloadTrailer:
		return awsSigning{}, nil, "refusing a chunk-signed upload (X-Amz-Content-Sha256: " + payload + "): every chunk of such a body carries a signature chained from the one in the header, so signing again would mean rewriting the whole body"
	case "":
		weight := int64(maxHashedBody)
		if 0 <= r.ContentLength && r.ContentLength <= maxHashedBody {
			weight = r.ContentLength
		}
		if err := s.hashBudget.Acquire(ctx, weight); err != nil {
			return awsSigning{}, nil, "this request waited for room in the airlock's budget for the bodies it hashes and ended before there was room: " + err.Error() + "; a call that carries its own X-Amz-Content-Sha256 needs no room in that budget at all"
		}
		release = func() { s.hashBudget.Release(weight) }
		body, err := io.ReadAll(io.LimitReader(r.Body, maxHashedBody+1))
		if err != nil {
			release()
			return awsSigning{}, nil, "reading this request's body to hash it: " + err.Error()
		}
		if len(body) > maxHashedBody {
			release()
			return awsSigning{}, nil, fmt.Sprintf("refusing a body of more than %d bytes that carries no X-Amz-Content-Sha256: the airlock reads a body only to hash it, and an upload this large has to carry its own hash header", maxHashedBody)
		}
		sum := sha256.Sum256(body)
		payload = hex.EncodeToString(sum[:])
		r.Body = io.NopCloser(bytes.NewReader(body))
	}

	return awsSigning{region: region, service: service, payload: payload, sessionRequired: hasSession}, release, ""
}

// signAWS answers the headers and the query the request goes upstream with, signed as signing
// says (prepareAWSSigning) with the real key values holds, or the reason it cannot be: a key with
// no key id or secret key, or with no session token where the request carries its placeholder.
// host is the Host the request leaves with, which is the host the signature covers.
func (s *Server) signAWS(ctx context.Context, r *http.Request, host string, signing awsSigning, values map[string]string) (http.Header, string, string) {
	credentials := aws.Credentials{
		AccessKeyID:     values[requests.SlotAWSAccessKeyID],
		SecretAccessKey: values[requests.SlotAWSSecretAccessKey],
		SessionToken:    values[requests.SlotAWSSessionToken],
	}
	if credentials.AccessKeyID == "" || credentials.SecretAccessKey == "" {
		return nil, "", awsMissingKeys
	}
	if signing.sessionRequired && credentials.SessionToken == "" {
		return nil, "", awsMissingSession
	}
	header := r.Header.Clone()
	hopheader.Remove(header)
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
	signer := v4.NewSigner(func(o *v4.SignerOptions) {
		o.DisableURIPathEscaping = signing.service == "s3"
	})
	if err := signer.SignHTTP(ctx, credentials, signed, signing.payload, signing.service, signing.region, s.clock.Now().UTC()); err != nil {
		return nil, "", "signing this request again with the real key: " + err.Error()
	}
	return header, signed.URL.RawQuery, ""
}
