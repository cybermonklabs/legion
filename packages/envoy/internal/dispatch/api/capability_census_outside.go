//go:build ignore

package api

var callbacks = map[string]Callback{
	"github.com/reearth/ygo/provider/websocket.Server.Apply": {Arg: 2, Param: 1,
		Runs: []string{
			"the function literal #5 in docs.Service.onLoadDocument",
			"the function literal #6 in docs.Service.onLoadDocument",
			"docs.servicePersistenceAdapter.StoreUpdateStored", "docs.servicePersistenceAdapter.StoreUpdateContext",
			"docs.servicePersistenceAdapter.StoreUpdate",
		},
		Code: map[string]string{
			"the function literal #5 in docs.Service.onLoadDocument": "c51729b2286ed7ed",
			"the function literal #6 in docs.Service.onLoadDocument": "9e70e2c6d7476861",
		},
		Reason: "Apply hands its callback transact, which runs the function it is handed inside the room's Doc.Transact (ygo " +
			"provider/websocket inject.go:362), whose commit fires the observers registered on the room's live document: the two " +
			"onLoadDocument registers as the room loads; those VerifyMark, applyCaptured and applyRemoteBatch hold while they run, which a " +
			"concurrent Apply's transaction meets since Apply holds no room lock across its callback, only signal a channel or copy the " +
			"update, so no summary keeps them and the walk has nothing of theirs to run; and ygo's own, of which only the " +
			"persistence queue runs module code on the committing goroutine: on a retired room persistStranded stores the update through " +
			"storeOne, which calls the adapter's StoreUpdateStored, StoreUpdateContext or StoreUpdate. No other code of the module observes " +
			"a live room's document; the function transact is handed is the call's own argument, which the walk enters with the function " +
			"that holds it"},
}

var resultOnly = map[string]string{
	"strings":                          "its functions compute their result from their arguments",
	"strconv":                          "its functions compute their result from their arguments",
	"errors":                           "its functions compute their result from their arguments; errors.As writes only through its pointer argument",
	"slices":                           "its functions compute their result from their arguments, and sort or modify only the slice they are given",
	"maps":                             "its functions compute their result from their arguments, and modify only the map they are given",
	"sort":                             "it orders the slice it is given and writes nothing else",
	"encoding/json":                    "it encodes and decodes values and writes nothing outside them",
	"fmt.Sprint":                       "it formats its arguments into its result",
	"fmt.Sprintf":                      "it formats its arguments into its result",
	"fmt.Sprintln":                     "it formats its arguments into its result",
	"fmt.Errorf":                       "it formats its arguments into a new error",
	"time.Time":                        "its value methods compute their result from the time",
	"time.Duration":                    "its value methods compute their result from the duration",
	"context.Background":               "it answers the empty context",
	"context.TODO":                     "it answers the empty context",
	"context.WithValue":                contextDerivedReason,
	"context.WithCancel":               contextDerivedReason,
	"context.WithCancelCause":          contextDerivedReason,
	"context.WithoutCancel":            contextDerivedReason,
	"context.WithTimeout":              contextDerivedReason,
	"context.WithDeadline":             contextDerivedReason,
	"context.WithTimeoutCause":         contextDerivedReason,
	"context.WithDeadlineCause":        contextDerivedReason,
	"context.Cause":                    "it answers the cause of the context's end, which it reads through the context's Value and Err, which the walk enters (methodsRun)",
	"context.Context":                  "its methods answer the context's deadline, end, error and values",
	"context.CancelFunc":               contextCancelReason,
	"context.CancelCauseFunc":          contextCancelReason,
	"bytes":                            "its functions compute their result from their arguments, and a Buffer's and a Reader's methods change only the value the caller holds",
	"unicode":                          "its functions compute their result from their arguments",
	"unicode/utf8":                     "its functions compute their result from their arguments",
	"unicode/utf16":                    "its functions compute their result from their arguments",
	"math":                             "its functions compute their result from their arguments",
	"cmp":                              "its functions compute their result from their arguments",
	"html":                             "its functions compute their result from their arguments",
	"mime":                             "its functions compute their result from their arguments",
	"encoding/hex":                     "it encodes its arguments into its result or the slice it is given",
	"encoding/base64":                  "it encodes and decodes its arguments into its result or the slice it is given",
	"encoding/binary":                  "it encodes and decodes its arguments into its result or the slice it is given",
	"encoding/json/jsontext":           "it reads JSON tokens from the reader it is given and writes nothing outside the decoder",
	"encoding/json/v2":                 "it encodes and decodes values and writes nothing outside them",
	"crypto/sha256":                    "its functions hash their arguments into their result",
	"crypto/subtle":                    "its functions compare their arguments",
	"hash/maphash":                     "a Hash hashes what it is written into its own state, which the caller holds",
	"container/list":                   "a List's methods change only the list the caller holds",
	"net/netip":                        "it parses and computes addresses from its arguments",
	"net/url":                          "it parses, escapes and builds URLs and query values from its arguments, and a Values' methods change only the map the caller holds",
	"regexp":                           "it compiles and matches expressions against its arguments",
	"net.SplitHostPort":                "it splits its argument",
	"net/http.DetectContentType":       "it reads the content type its argument's bytes show",
	"syscall.Errno.Error":              "it renders the error number",
	"time.Now":                         "it reads the clock",
	"time.Since":                       "it reads the clock",
	"time.Parse":                       "it parses its argument",
	"time.ParseInLocation":             "it parses its argument in the location it is handed",
	"time.Unix":                        "it builds a time from its arguments",
	"time.UnixMilli":                   "it builds a time from its argument",
	"runtime.Callers":                  "it reads the calling goroutine's stack into the slice it is given",
	"runtime.CallersFrames":            "it reads the frames of the program counters it is given",
	"runtime.Frames.Next":              "it reads the next frame of the program counters it holds",
	"runtime/debug.Stack":              "it reads the calling goroutine's stack",
	"runtime/debug.SetMemoryLimit(-1)": "with a negative limit it answers the process's memory limit and sets nothing (runtime/debug's doc)",
	"crypto/rand.Read":                 "it reads the operating system's random source into the slice it is handed",
	"sync.Mutex.Lock":                  syncLockReason,
	"sync.Mutex.Unlock":                syncLockReason,
	"sync.RWMutex.Lock":                syncLockReason,
	"sync.RWMutex.Unlock":              syncLockReason,
	"sync.RWMutex.RLock":               syncLockReason,
	"sync.RWMutex.RUnlock":             syncLockReason,
	"log/slog": "a log line, no state the API serves: cmd/dispatch installs slog.New(slog.NewTextHandler(os.Stderr, nil)) as the default (startup_preflight.go), " +
		"and the other loggers it builds write to standard error or to the command's own output, a stream and no store",
	"container/heap": "Init, Push, Pop, Remove and Fix reorder the heap.Interface the caller hands them, in-process state the caller holds " +
		"(ciphertoken's answerCache.expiries, under the cache's lock), through its Len, Less, Swap, Push and Pop, which the walk enters as the " +
		"handed value's methods, and write nothing else (heap.go)",
	"reflect.DeepEqual":              reflectReason,
	"reflect.New":                    reflectReason,
	"reflect.PointerTo":              reflectReason,
	"reflect.TypeFor":                reflectReason,
	"reflect.TypeOf":                 reflectReason,
	"reflect.ValueOf":                reflectReason,
	"reflect.Zero":                   reflectReason,
	"reflect.StructField.IsExported": reflectReason,
	"reflect.StructTag.Get":          reflectReason,
	"reflect.Type.Elem":              reflectReason,
	"reflect.Type.Field":             reflectReason,
	"reflect.Type.FieldByName":       reflectReason,
	"reflect.Type.Fields":            reflectReason,
	"reflect.Type.Implements":        reflectReason,
	"reflect.Type.Kind":              reflectReason,
	"reflect.Type.Name":              reflectReason,
	"reflect.Type.NumField":          reflectReason,
	"reflect.Type.PkgPath":           reflectReason,
	"reflect.Type.String":            reflectReason,
	"reflect.Value.Elem":             reflectReason,
	"reflect.Value.Equal":            reflectReason,
	"reflect.Value.Field":            reflectReason,
	"reflect.Value.Index":            reflectReason,
	"reflect.Value.Int":              reflectReason,
	"reflect.Value.Interface":        reflectReason,
	"reflect.Value.IsNil":            reflectReason,
	"reflect.Value.IsValid":          reflectReason,
	"reflect.Value.Kind":             reflectReason,
	"reflect.Value.Len":              reflectReason,
	"reflect.Value.MapIndex":         reflectReason,
	"reflect.Value.MapKeys":          reflectReason,
	"reflect.Value.NumField":         reflectReason,
	"reflect.Value.Type":             reflectReason,
	"reflect.Value.Uint":             reflectReason,

	"sync.Map.Load":                     inProcessReason,
	"sync.Map.LoadOrStore":              inProcessReason,
	"sync.Once.Do":                      inProcessReason + ": it runs the function it is handed once, which the walk follows",
	"sync.OnceValue":                    inProcessReason + ": it answers a function that runs the one it is handed once, which the walk follows",
	"sync.Pool.Get":                     inProcessReason,
	"sync.WaitGroup.Add":                inProcessReason,
	"sync.WaitGroup.Done":               inProcessReason,
	"sync.WaitGroup.Go":                 inProcessReason + ": it runs the function it is handed, which the walk follows",
	"sync.WaitGroup.Wait":               inProcessReason,
	"sync/atomic.Bool.CompareAndSwap":   inProcessReason,
	"sync/atomic.Bool.Load":             inProcessReason,
	"sync/atomic.Int64.Add":             inProcessReason,
	"sync/atomic.Int64.Load":            inProcessReason,
	"sync/atomic.Int64.Store":           inProcessReason,
	"sync/atomic.Pointer.Load":          inProcessReason,
	"sync/atomic.Pointer.Store":         inProcessReason,
	"sync/atomic.Uint64.Add":            inProcessReason,
	"sync/atomic.Uint64.CompareAndSwap": inProcessReason,
	"sync/atomic.Uint64.Load":           inProcessReason,
	"time.NewTicker":                    inProcessReason,
	"time.NewTimer":                     inProcessReason,
	"time.Ticker.Stop":                  inProcessReason,
	"time.Timer.Stop":                   inProcessReason,
	"compress/flate.NewWriter":          "it builds a compressor in memory that keeps the writer it is handed and writes nothing to it (compressor.init, deflate.go)",
	"compress/gzip.NewWriterLevel":      "it builds a gzip writer in memory that keeps the writer it is handed and writes nothing to it (Writer.init, gzip.go)",
	"crypto/hmac.New":                   "it builds a keyed hash in memory",
	"crypto/hmac.Equal":                 "it compares two MACs in constant time",
	"crypto/cipher.AEAD.Open":           "it decrypts and authenticates its argument into its result",
	"crypto/cipher.AEAD.Seal":           "it encrypts and authenticates its argument into its result",
	"hash.Hash.Sum":                     "it appends the hash's digest to its argument",
	"hash.Hash.Write":                   "it feeds the running sum the hash keeps in the process's memory, and returns no error (hash.Hash's doc)",
	"math/bits.OnesCount64":             "it counts its argument's set bits",
	"net/http.ParseTime":                "it parses an HTTP date",
	"time.Until":                        "it answers the time from the process's clock to its argument",
	"io.LimitReader":                    "it wraps a reader, reading nothing until its result is read, which runs the reader's Read, which the walk enters (methodsRun)",
	"io.TeeReader": "it wraps a reader and the writer it copies into, reading nothing until its result is read, which runs the reader's Read and " +
		"the writer's Write, which the walk enters (methodsRun)",
	"io.ReadAll":            "it reads the reader it is handed to its end into its result",
	"os.Getenv":             "it reads the process's environment",
	"os.ReadFile":           "it reads a file",
	"runtime.GOMAXPROCS(0)": "with 0 it reads the process's thread limit and sets nothing",
	"context.AfterFunc": "an in-process registration: it runs the function it is handed, which the walk follows, once its context ends, " +
		"and holds no state outside the process",
	"api.parentStatusConflict.Error fmt.Fprintf": "it formats into the strings.Builder the method builds its words in (parent_status_rule.go)",
	"specform.Message fmt.Fprintf":               "it formats into the strings.Builder specform's refusal builds its words in (message.go)",
	"specform.ChangesReason fmt.Fprintf":         "it formats into the strings.Builder specform's refusal builds its words in (message.go)",
	"auth.mac io.Writer.Write":                   "it writes into the HMAC the function builds (hmac.New, session.go), which hashes and stores nothing",
	"api.boundaryMask.Write io.Writer.Write": "it writes into the digest bodyDigest wraps it around (request_keys.go), a hash of the keyed body, " +
		"which stores nothing",
	"githubrate.graphQLQuotaInput.Read io.Reader.Read": "it reads the reader readGraphQLQuotaEnvelope wraps, cut at the read-ahead bound: the read end of " +
		"the in-process pipe a GitHub GraphQL answer's body feeds (observeQuotaBody, through gzip.NewReader for a gzip answer), or a bytes.Reader " +
		"over a refusal's buffered body (classifyGraphQLQuotaFailure, graphql_quota.go)",
	"githubrate.quotaObservingBody.Read io.Reader.Read": "it reads the body it wraps: the body of a GitHub answer a quota observer watches, which " +
		"observeQuotaBody puts the wrapper over (response.Body, graphql_quota.go:98) for ObserveGraphQLQuotaResponse and observeHTTPQuotaBody (quota.go)",
	"githubrate.quotaObservingBody.Read io.PipeWriter.Write": "it hands the bytes it read to the in-process pipe observeQuotaBody makes (io.Pipe, " +
		"graphql_quota.go:91), whose read end the goroutine there parses for the answer's quota; the pipe holds nothing outside the process",
	"githubrate.quotaObservingBody.finish io.PipeWriter.Close": "it closes the write end of that in-process pipe, which ends the parsing " +
		"goroutine's read (graphql_quota.go)",
	"githubrate.quotaObservingBody.finish io.PipeWriter.CloseWithError": "it closes the write end of that in-process pipe with io.ErrClosedPipe, " +
		"which ends the parsing goroutine's read (graphql_quota.go)",
	"api.withReadViewer sync/atomic.Bool.Store": "it marks read, in the process's memory, the lazyViewer the call is handed, which its caller made " +
		"for that context alone (withHeldViewer, the judge's held viewer; snapshotViewerOf; withRequestViewer, graph_reader.go), before it puts it on " +
		"the context it answers",
	"api.acquireGzip compress/gzip.Writer.Reset":            "it points a pooled compressor at the response it compresses, the route's own answer",
	"api.compressingWriter.pass compress/gzip.Writer.Write": "it compresses the route's own answer into the response",
	"api.drainingWriter.begin io.CopyN":                     "it drains the request's own body into io.Discard (body_drain.go)",
	"api.server.readFor net/http.NewResponseController":     "it reaches the request's own connection, to bound how long its body is read",
	"cipheraddr.Address.Format fmt.Fprintf":                 "it prints the address into the fmt.State fmt hands the method, fmt's own buffer for the value it formats (brokeraddr.go)",
	"cipheraddr.Address.Format fmt.FormatString":            "it rebuilds the directive from the fmt.State and the verb fmt hands the method, and writes nothing (brokeraddr.go)",
	"pgmigrate.LockTimeoutError.Error fmt.Fprintf":          "it formats into the strings.Builder the method builds its words in (lock.go)",
	"docs.pageUpdateRefusal.Error fmt.Fprintf":              "it formats into the strings.Builder the method builds its words in (page_update_check.go)",
	"accesslog.recorder.ReadFrom io.Copy":                   "it copies the body it is handed into the answer it records, the route's own response (accesslog.go)",
	"accesslog.recorder.ReadFrom io.ReaderFrom.ReadFrom":    "it hands the body to the ReadFrom of the answer it records, the route's own response (accesslog.go)",
	"accesslog.sourceRead.Read io.Reader.Read":              "it reads the streamed body it wraps for the server's copy into the route's own response (accesslog.go)",
	"agentloop.limitedBody.Read io.Reader.Read":             "it reads the provider's answer body it wraps, cut at its limit (transport.go)",
	"agentloop.limitedBody.Read sync/atomic.Bool.Store":     "it marks in the process's memory that the body ran past its limit (transport.go)",
	"agentloop.stopCheckedBody.Read io.Reader.Read":         "it reads the provider's stream body it wraps, watching for its message_stop (transport.go)",
	"api.compressingWriter.ReadFrom io.Copy":                "it copies the body it is handed into the answer it compresses, the route's own response",
	"api.compressingWriter.ReadFrom io.ReaderFrom.ReadFrom": "it hands the body to the ReadFrom of the answer it wraps, the route's own response",
	"api.drainedBody.Read io.Reader.Read":                   "it reads the request's own body it wraps, counting what was read (body_drain.go)",
	"api.countedBody.Read io.Reader.Read":                   "it reads the request's own body it wraps, counting what was read for the request's Idempotency-Key (request_key_received.go)",
	"api.pastAnswer.ReadFrom io.Copy":                       "it copies the body it is handed into the answer it wraps, or into io.Discard once refused (as_of_answer.go)",
	"api.pastAnswer.ReadFrom io.ReaderFrom.ReadFrom":        "it hands the body to the ReadFrom of the answer it wraps or holds, the route's own response",
	"api.successorWriter.ReadFrom io.Copy":                  "it copies the body it is handed into the answer it wraps, the route's own response",
	"api.successorWriter.ReadFrom io.ReaderFrom.ReadFrom":   "it hands the body to the ReadFrom of the answer it wraps, the route's own response",
	"api.taggingWriter.ReadFrom io.Copy":                    "it copies the body it is handed into the answer it wraps, the route's own response",
	"api.taggingWriter.ReadFrom io.ReaderFrom.ReadFrom":     "it hands the body to the ReadFrom of the answer it wraps or holds, the route's own response",
	"api.typedWriter.ReadFrom io.Copy":                      "it copies the body it is handed into the answer it wraps, the route's own response",
	"api.typedWriter.ReadFrom io.ReaderFrom.ReadFrom":       "it hands the body to the ReadFrom of the answer it wraps, the route's own response",
	"envoy.windowedBody.Read io.Reader.Read":                "it reads the listener's answer body it wraps (client.go)",
	"files.VerifyingReader.Read io.Reader.Read":             "it reads the stored object's body it wraps, checking its size and hash (store.go)",
	"githubapp.restBody.Read io.Reader.Read":                "it reads GitHub's answer body it wraps, cut at its limit (rest.go)",
	"oauthrefusal.readOf.Read io.Reader.Read":               "it reads the answer body it wraps, keeping its first bytes and error (record.go)",
	"clock.realTimer.Reset time.Timer.Reset":                "it resets the process's own timer the clock made, in-process state (clock.go)",
	"api.server.readFor net/http.ResponseController.SetReadDeadline": "it bounds how long the request's own connection is read, " +
		"a deadline of this process's socket",
	"api.spillWriter.Write os.File.Write": "it writes the keyed request's body to the temporary file readKeyedBody creates for that request " +
		"alone (os.CreateTemp, request_keys.go), which the request's keyedBody.close closes and removes",
	"pmdoc.readSource io.RuneReader.ReadRune": "the ReadRune of the reader the function hands parser.Parser.Parse, lastLineColumns, comes from the goldmark reader " +
		"it embeds (text.NewReader, lines.go), which reads a rune of its own source and moves only itself (reader.go)",
	"mentions.linkRanges io.RuneReader.ReadRune": "the function hands parser.Parser.Parse goldmark's own reader (text.NewReader, runes.go), whose ReadRune " +
		"reads a rune of its own source and moves only itself (reader.go); the walk reads the reader as any type the module converts to text.Reader",
}

var valueMethods = map[string]string{
	"bus.severableConn.Read": "it reads the NATS connection's socket through its embedded net.Conn, the socket the dialer dialed, which the census " +
		"reads as any net.Conn of the module, this entry and docs.awarenessLimitConn.Read among them, each held by its own entry; and it keeps the " +
		"server's first INFO line, which firstLine.add decodes with encoding/json into serverINFO's three strings, in the connection's own memory " +
		"(firstLine, info): a severableConn is the net.Conn the bus's dialer (severableDialer.Dial, sever.go) makes for nats.go, at the listener's " +
		"start, and only nats.go reads it, so no value the capability route's walk holds is one",
	"bus.severableConn.Write": "it writes to the NATS connection's socket: a severableConn is the net.Conn the bus's dialer (severableDialer.Dial, sever.go) " +
		"makes for nats.go, at the listener's start, and only nats.go writes to it, so no value the capability route's walk holds is one",
	"docs.upgradeHeaderConn.Write": "it writes to a socket's hijacked connection: upgradeHeaderWriter.Hijack (socket_admission.go) makes it for the " +
		"websocket upgrade of a live or document socket's request, and only that upgrade and its socket writer write to it; the capability route " +
		"upgrades no connection, so no value its walk holds is one",
	"docs.socketEndConn.Write": "it writes ygo's frames to a document socket's hijacked connection: awarenessLimitWriter.Hijack (awareness_limit.go) makes it " +
		"on a document socket's upgrade, and only ygo's websocket writer writes to it, so no value the capability route's walk holds is one",
	"docs.awarenessLimitConn.Read": "it reads the frames a document socket's peer sends: awarenessLimitWriter.Hijack (awareness_limit.go) makes it over the " +
		"hijacked connection on a document socket's upgrade and resets the upgrade's reader onto it, and only ygo's websocket reader reads it, so no value " +
		"the capability route's walk holds is one",
}

const syncLockReason = "an in-process lock, no state outside the process"

const inProcessReason = "in-process state, no state outside the process"

const (
	contextDerivedReason = "it derives a new context from the one it is given and writes nothing; the new context runs the given one's Deadline, " +
		"Done, Err and Value, which the walk enters (methodsRun)"
	contextCancelReason = "it ends the context it was made with, which only the work under that context reads, reading the context that one was " +
		"derived from through its Done and Value, which the walk enters (methodsRun)"
)

const reflectReason = "it reads or builds a type or a value and calls no function of it"

var thirdParty = map[string]ThirdPartyRead{
	"github.com/google/uuid.Parse":       {Module: uuidModule, Version: uuidVersion, Reason: "it parses its argument"},
	"github.com/google/uuid.UUID.String": {Module: uuidModule, Version: uuidVersion, Reason: "it renders the id"},
	"github.com/google/uuid.NewString":   {Module: uuidModule, Version: uuidVersion, Reason: "it reads crypto/rand into a new id and writes nothing"},
	"github.com/google/uuid.Must":        {Module: uuidModule, Version: uuidVersion, Reason: "it answers the id it is handed, and panics on the error beside it (uuid.go)"},
	"github.com/google/uuid.NewRandomFromReader": {Module: uuidModule, Version: uuidVersion, Followed: []string{"pmdoc.blockIDBytes.Read"},
		Reason: "it reads sixteen bytes from the reader it is handed through io.ReadFull and sets the id's version and variant bits (version4.go); " +
			"the module hands it pmdoc's blockIDEntropy alone (block_ids.go), whose Read the walk follows"},
	"golang.org/x/text/cases.Lower": {Module: textModule, Version: textVersion, Reason: "it builds a caser"},
	"golang.org/x/text/cases.Upper": {Module: textModule, Version: textVersion, Reason: "it builds a caser"},
	"golang.org/x/text/cases.Caser.String": {Module: textModule, Version: textVersion,
		Reason: "it maps its argument into its result, changing only the caser the caller holds"},
	"golang.org/x/text/cases.Fold":               {Module: textModule, Version: textVersion, Reason: "it builds a caser"},
	"golang.org/x/text/unicode/norm.Form.String": {Module: textModule, Version: textVersion, Reason: "it maps its argument into its normal form"},
	"github.com/coreos/go-oidc/v3/oidc.IDToken.Claims": {Module: oidcModule, Version: oidcVersion,
		Reason: "it decodes the claims the token holds into its argument"},
	"authelia.com/provider/oauth2.ErrorToRFC6749Error": {Module: autheliaModule, Version: autheliaVersion,
		Reason: "it answers its argument as an RFC 6749 error, or a new one wrapping it"},
	"authelia.com/provider/oauth2/handler/rfc9449.ParseProof": {Module: autheliaModule, Version: autheliaVersion,
		Reason: "it parses the proof and checks its header, key and signature, and stores nothing"},
	"golang.org/x/oauth2.Token.Extra": {Module: oauth2Module, Version: oauth2Version, Reason: "it reads a field of the token's raw response"},
	"authelia.com/provider/oauth2/handler/rfc9449.DefaultStrategy.ValidateResourceAccess": {Module: autheliaModule, Version: autheliaVersion,
		Reason: "it checks the DPoP proof against the token and asks the strategy's configuration and storage, which the verifier hands it " +
			"(ciphertoken.Options.Replay, cmd/dispatch/startup_auth.go; brokertoken.go: proofConfig, withoutNonces), whether the proof is spent",
		Followed: []string{
			"ciphertoken.proofConfig.GetDPoPAllowedJWSAlgorithms", "ciphertoken.proofConfig.GetDPoPClockSkew", "ciphertoken.proofConfig.GetDPoPProofLifespan",
			"ciphertoken.proofConfig.GetDPoPNonceLifespan", "ciphertoken.withoutNonces.CreateDPoPNonce", "ciphertoken.withoutNonces.IsDPoPNonceValid",
			"dpopreplay.DPoPProofs.CheckAndSetDPoPProofUsed",
		}},
	"github.com/coreos/go-oidc/v3/oidc.IDTokenVerifier.Verify": {Module: oidcModule, Version: oidcVersion,
		Reason: "it checks the token's claims and hands its signature to the key set the module gives it (oidc.keySet, keyset.go; " +
			"gooidc.NewVerifier in verifier.go and iap.go)",
		Followed: []string{"oidc.keySet.VerifySignature"}},
	"github.com/coreos/go-oidc/v3/oidc.NewProvider": {Module: oidcModule, Version: oidcVersion,
		Reason: "it GETs the issuer's discovery document (<issuer>/.well-known/openid-configuration) with the context's HTTP client or " +
			"http.DefaultClient, refuses one that names another issuer, and answers a Provider of its fields and its body (oidc.go): an " +
			"outbound read that writes nothing of the module's, which oidc.newKeys and oidc.discoverCodeFlow make at an issuer's first use"},
	"github.com/coreos/go-oidc/v3/oidc.Provider.Claims": {Module: oidcModule, Version: oidcVersion,
		Reason: "it unmarshals the discovery document's body the provider holds into its argument (oidc.go)"},
	"github.com/coreos/go-oidc/v3/oidc.Provider.Endpoint": {Module: oidcModule, Version: oidcVersion,
		Reason: "it answers the authorization, device and token endpoints the provider holds (oidc.go)"},
	"github.com/coreos/go-oidc/v3/oidc.NewVerifier": {Module: oidcModule, Version: oidcVersion,
		Reason: "it answers a verifier of the issuer, key set and config it is handed (verify.go), reading and storing nothing"},
	"github.com/grafana/ai-sdk/providers/azure.NewAnthropic": {Module: grafanaAzureModule, Version: grafanaAzureVersion,
		Reason: "it checks its model and deployment names, builds the foundry config's request options, reads ANTHROPIC_CUSTOM_HEADERS and " +
			"answers a model of them (anthropic.go), calling and sending nothing until the model is used"},
	"github.com/grafana/ai-sdk/providers/anthropic.WithRequestOptions": {Module: grafanaAnthropicModule, Version: grafanaAnthropicVersion,
		Reason: "it answers an option that appends the request options it is handed to the model it is applied to (options.go)"},
	"github.com/anthropics/anthropic-sdk-go/option.WithHTTPClient": {Module: anthropicModule, Version: anthropicVersion,
		Reason: "it answers an option that sets the request config's HTTP client to the one it is handed (requestoption.go)"},
	"github.com/anthropics/anthropic-sdk-go/option.WithMaxRetries": {Module: anthropicModule, Version: anthropicVersion,
		Reason: "it answers an option that sets the request config's retry count (requestoption.go)"},
	"github.com/go-jose/go-jose/v4.ParseSignedCompact": {Module: joseModule, Version: joseVersion,
		Reason: "it splits and decodes the compact serialization of a JWS it is handed into the JSONWebSignature it answers (jws.go), storing nothing"},
	"github.com/go-jose/go-jose/v4.JSONWebSignature.Verify": {Module: joseModule, Version: joseVersion,
		Reason: "it checks the signature against the key it is handed and answers the payload (signing.go); the key oidc.keySet hands it is a " +
			"crypto.PublicKey that oidc.Keys selects from a parsed set (selectKey, keys.go), no module type that could call back into the module"},
	"golang.org/x/sync/singleflight.Group.Do": {Module: syncModule, Version: syncVersion,
		Reason: "an in-process deduplication of calls: it runs the function it is handed, which the walk follows, and holds no state outside the process"},
	"golang.org/x/sync/singleflight.Group.DoChan": {Module: syncModule, Version: syncVersion,
		Reason: "an in-process deduplication of calls: it runs the function it is handed, which the walk follows, and holds no state outside the process"},
	pgxModule + "/pgtype.NewMap": {Module: pgxModule, Version: pgxVersion,
		Reason: "it initializes pgtype's default codec map once and allocates the new Map's type and plan maps and wrap-function slices " +
			"(pgtype.go, pgtype_default.go); it opens no connection and calls no codec or callback supplied by the module"},
	pgxModule + "/pgtype.NewCompositeBinaryScanner": {Module: pgxModule, Version: pgxVersion,
		Reason: "it reads the field count of the binary composite it is handed into the scanner it answers (composite.go)"},
	pgxModule + "/pgtype.CompositeBinaryScanner.FieldCount": {Module: pgxModule, Version: pgxVersion, Reason: pgtypeCompositeReason},
	pgxModule + "/pgtype.CompositeBinaryScanner.Next": {Module: pgxModule, Version: pgxVersion,
		Reason: "it reads the next field's OID and bytes from the composite the scanner holds (composite.go)"},
	pgxModule + "/pgtype.CompositeBinaryScanner.OID":   {Module: pgxModule, Version: pgxVersion, Reason: pgtypeCompositeReason},
	pgxModule + "/pgtype.CompositeBinaryScanner.Bytes": {Module: pgxModule, Version: pgxVersion, Reason: pgtypeCompositeReason},
	pgxModule + "/pgtype.CompositeBinaryScanner.Err":   {Module: pgxModule, Version: pgxVersion, Reason: pgtypeCompositeReason},
	pgxModule + "/pgtype.Map.PlanScan": {Module: pgxModule, Version: pgxVersion,
		Reason: "it picks a scan plan by the field's OID and the target's type, through the map's codecs, which the store registers from pgtype's own " +
			"(store.scanTimestampsInUTC), and pgtype's own wrap functions, keeping the map's type cache in the process's memory (pgtype.go planScan)"},
	pgxModule + "/pgtype.ScanPlan.Scan": {Module: pgxModule, Version: pgxVersion,
		Reason: "it decodes the field's bytes into the target it is handed, with a plan Map.PlanScan made of pgtype's own codecs"},
	pgxModule + ".Conn.PgConn":   {Module: pgxModule, Version: pgxVersion, Reason: "it answers the low-level connection the connection holds (conn.go)"},
	pgxModule + ".Conn.IsClosed": {Module: pgxModule, Version: pgxVersion, Reason: "it reads whether the connection is closed (conn.go)"},
	pgxModule + "/pgconn.PgConn.IsBusy": {Module: pgxModule, Version: pgxVersion,
		Reason: "it reads whether the connection is sending a statement or reading its result (pgconn.go)"},
	pgxModule + "/pgconn.PgConn.TxStatus": {Module: pgxModule, Version: pgxVersion,
		Reason: "it reads the transaction status the server last reported on the connection (pgconn.go)"},
	pgxModule + "/pgconn.PgConn.CustomData": {Module: pgxModule, Version: pgxVersion,
		Reason: "it answers the map the connection keeps in the process's memory for its user's own data (pgconn.go), which only store's " +
			"argumentReleaser reads and writes, to mark a connection a statement handed large arguments"},
	pgxModule + ".Conn.Close": {Module: pgxModule, Version: pgxVersion,
		Reason: "store.argumentReleaser.TraceRelease closes the connection the pool's release hands it where its overwrite of a large " +
			"statement's kept arguments failed; pgxpool destroys a closed connection rather than keep it (pgxpool/conn.go), so the close ends " +
			"one connection of the pool and changes no row"},
	pgxModule + "/pgxpool.Pool.Acquire": {Module: pgxModule, Version: pgxVersion,
		Reason: "it takes an idle connection or opens one, and may ping it first (pgxpool/pool.go); store.open sets no PrepareConn, BeforeAcquire " +
			"or AfterRelease, and its new-connection hooks only register timestamp codecs (scanTimestampsInUTC) and keep the session's default " +
			"timeout in a session-local setting (recordDefaultStatementTimeout), changing no row; its acquire tracer records request timing",
		Followed: []string{"store.requestTimer.TraceAcquireStart", "store.requestTimer.TraceAcquireEnd"}},
	pgxModule + "/pgxpool.Conn.Release": {Module: pgxModule, Version: pgxVersion,
		Reason: "it runs the pool's release tracer before returning the connection (pgxpool/conn.go), then keeps or destroys it; store.open sets " +
			"no AfterRelease, and its argumentReleaser.TraceRelease sends only the SELECT that overwrites retained arguments or closes the connection",
		Followed: []string{"store.argumentReleaser.TraceRelease"}},
	goldmarkModule + "/ast.Node.Kind":                      goldmarkRead,
	goldmarkModule + "/ast.Node.Type":                      goldmarkRead,
	goldmarkModule + "/ast.Node.Parent":                    goldmarkRead,
	goldmarkModule + "/ast.Node.FirstChild":                goldmarkRead,
	goldmarkModule + "/ast.Node.LastChild":                 goldmarkRead,
	goldmarkModule + "/ast.Node.NextSibling":               goldmarkRead,
	goldmarkModule + "/ast.Node.PreviousSibling":           goldmarkRead,
	goldmarkModule + "/ast.Node.ChildCount":                goldmarkRead,
	goldmarkModule + "/ast.Node.HasChildren":               goldmarkRead,
	goldmarkModule + "/ast.Node.Lines":                     goldmarkRead,
	goldmarkModule + "/ast.Node.Pos":                       goldmarkRead,
	goldmarkModule + "/ast.Node.Attribute":                 goldmarkRead,
	goldmarkModule + "/ast.Node.HasBlankPreviousLines":     goldmarkRead,
	goldmarkModule + "/ast.BaseNode.Attribute":             goldmarkRead,
	goldmarkModule + "/ast.BaseNode.AttributeString":       goldmarkRead,
	goldmarkModule + "/ast.BaseNode.ChildCount":            goldmarkRead,
	goldmarkModule + "/ast.BaseNode.FirstChild":            goldmarkRead,
	goldmarkModule + "/ast.BaseNode.LastChild":             goldmarkRead,
	goldmarkModule + "/ast.BaseNode.NextSibling":           goldmarkRead,
	goldmarkModule + "/ast.BaseNode.Parent":                goldmarkRead,
	goldmarkModule + "/ast.BaseNode.Pos":                   goldmarkRead,
	goldmarkModule + "/ast.BaseNode.PreviousSibling":       goldmarkRead,
	goldmarkModule + "/ast.BaseBlock.Lines":                goldmarkRead,
	goldmarkModule + "/ast.Text.HardLineBreak":             goldmarkRead,
	goldmarkModule + "/ast.Text.SoftLineBreak":             goldmarkRead,
	goldmarkModule + "/ast.Text.IsRaw":                     goldmarkRead,
	goldmarkModule + "/ast.Text.Value":                     goldmarkRead,
	goldmarkModule + "/ast.AutoLink.Label":                 goldmarkRead,
	goldmarkModule + "/ast.FencedCodeBlock.Language":       goldmarkRead,
	goldmarkModule + "/ast.HTMLBlock.HasClosure":           goldmarkRead,
	goldmarkModule + "/ast.List.IsOrdered":                 goldmarkRead,
	goldmarkModule + "/ast.NodeKind.String":                goldmarkRead,
	goldmarkModule + "/extension/ast.Alignment.String":     goldmarkRead,
	goldmarkModule + "/text.Segment.IsEmpty":               goldmarkRead,
	goldmarkModule + "/text.Segment.Value":                 goldmarkRead,
	goldmarkModule + "/text.Segment.WithStart":             goldmarkRead,
	goldmarkModule + "/text.Segment.WithStop":              goldmarkRead,
	goldmarkModule + "/text.Segments.At":                   goldmarkRead,
	goldmarkModule + "/text.Segments.Len":                  goldmarkRead,
	goldmarkModule + "/util.FindClosure":                   goldmarkRead,
	goldmarkModule + "/util.FindEmailIndex":                goldmarkRead,
	goldmarkModule + "/util.FindURLIndex":                  goldmarkRead,
	goldmarkModule + "/parser.Delimiter.CalcComsumption":   goldmarkRead,
	goldmarkModule + "/util.IsBlank":                       goldmarkRead,
	goldmarkModule + "/util.IsPunct":                       goldmarkRead,
	goldmarkModule + "/util.IsPunctRune":                   goldmarkRead,
	goldmarkModule + "/util.IsSpace":                       goldmarkRead,
	goldmarkModule + "/util.IsSpaceRune":                   goldmarkRead,
	goldmarkModule + "/util.ToRune":                        goldmarkRead,
	goldmarkModule + "/text.Reader.Source":                 goldmarkRead,
	goldmarkModule + "/text.Reader.Peek":                   goldmarkRead,
	goldmarkModule + "/text.Reader.PeekLine":               goldmarkRead,
	goldmarkModule + "/text.Reader.PrecendingCharacter":    goldmarkRead,
	goldmarkModule + "/text.Reader.Value":                  goldmarkRead,
	goldmarkModule + "/text.Reader.Position":               goldmarkRead,
	goldmarkModule + "/ast.BaseNode.RemoveChild":           goldmarkChange,
	goldmarkModule + "/ast.BaseNode.SetAttribute":          goldmarkChange,
	goldmarkModule + "/ast.BaseNode.SetPos":                goldmarkChange,
	goldmarkModule + "/ast.NewRawTextSegment":              goldmarkChange,
	goldmarkModule + "/ast.Node.InsertAfter":               goldmarkChange,
	goldmarkModule + "/ast.Node.InsertBefore":              goldmarkChange,
	goldmarkModule + "/ast.Node.RemoveChild":               goldmarkChange,
	goldmarkModule + "/ast.Node.ReplaceChild":              goldmarkChange,
	goldmarkModule + "/ast.Node.SetAttribute":              goldmarkChange,
	goldmarkModule + "/ast.Walk":                           goldmarkChange,
	goldmarkModule + "/parser.Context.Get":                 goldmarkChange,
	goldmarkModule + "/parser.Context.Set":                 goldmarkChange,
	goldmarkModule + "/parser.NewContext":                  goldmarkChange,
	goldmarkModule + "/parser.WithContext":                 goldmarkChange,
	goldmarkModule + "/text.NewReader":                     goldmarkChange,
	goldmarkModule + "/text.Reader.ResetPosition":          goldmarkChange,
	goldmarkModule + "/text.Reader.LineOffset":             goldmarkChange,
	goldmarkModule + "/text.Reader.SetPosition":            goldmarkChange,
	goldmarkModule + "/text.Reader.SetPadding":             goldmarkChange,
	goldmarkModule + "/text.Reader.Advance":                goldmarkChange,
	goldmarkModule + "/text.Reader.AdvanceAndSetPadding":   goldmarkChange,
	goldmarkModule + "/text.Reader.AdvanceToEOL":           goldmarkChange,
	goldmarkModule + "/text.Reader.AdvanceLine":            goldmarkChange,
	goldmarkModule + "/text.Reader.SkipSpaces":             goldmarkChange,
	goldmarkModule + "/text.Reader.SkipBlankLines":         goldmarkChange,
	goldmarkModule + "/text.Reader.Match":                  goldmarkChange,
	goldmarkModule + "/text.Reader.FindSubMatch":           goldmarkChange,
	goldmarkModule + "/text.Reader.FindClosure":            goldmarkChange,
	goldmarkModule + "/ast.Node.AppendChild":               goldmarkChange,
	goldmarkModule + "/ast.BaseNode.RemoveChildren":        goldmarkChange,
	goldmarkModule + "/ast.MergeOrAppendTextSegment":       goldmarkChange,
	goldmarkModule + "/ast.MergeOrReplaceTextSegment":      goldmarkChange,
	goldmarkModule + "/ast.NewAutoLink":                    goldmarkChange,
	goldmarkModule + "/ast.NewEmphasis":                    goldmarkChange,
	goldmarkModule + "/ast.NewRawHTML":                     goldmarkChange,
	goldmarkModule + "/ast.NewTextSegment":                 goldmarkChange,
	goldmarkModule + "/ast.Text.SetHardLineBreak":          goldmarkChange,
	goldmarkModule + "/ast.Text.SetSoftLineBreak":          goldmarkChange,
	goldmarkModule + "/extension/ast.NewFootnoteLink":      goldmarkChange,
	goldmarkModule + "/extension/ast.NewStrikethrough":     goldmarkChange,
	goldmarkModule + "/extension/ast.NewTaskCheckBox":      goldmarkChange,
	goldmarkModule + "/parser.Context.IsInLinkLabel":       goldmarkChange,
	goldmarkModule + "/parser.Delimiter.ConsumeCharacters": goldmarkChange,
	goldmarkModule + "/parser.NewDelimiter":                goldmarkChange,
	goldmarkModule + "/text.NewBlockReader":                goldmarkChange,
	goldmarkModule + "/text.NewSegment":                    goldmarkChange,
	goldmarkModule + "/text.Segments.Append":               goldmarkChange,
	ygoModule + "/awareness.Awareness.EncodeUpdate":        ygoRead,
	ygoModule + "/awareness.Awareness.GetStates":           ygoRead,
	ygoModule + "/encoding.Decoder.ReadVarString":          ygoRead,
	ygoModule + "/encoding.Decoder.ReadVarUint":            ygoRead,
	ygoModule + "/encoding.Decoder.Remaining":              ygoRead,
	ygoModule + "/encoding.EncodeBytes":                    ygoRead,
	ygoModule + "/encoding.Encoder.WriteRaw":               ygoRead,
	ygoModule + "/encoding.Encoder.WriteVarString":         ygoRead,
	ygoModule + "/encoding.Encoder.WriteVarUint":           ygoRead,
	ygoModule + "/encoding.NewDecoder":                     ygoRead,
	ygoModule + "/crdt.YXmlFragment.Children": {Module: ygoModule, Version: ygoVersion,
		Reason: "it lists the fragment's live children in a new slice (yxml.go) and changes no item of the document"},
	ygoModule + "/crdt.YXmlElement.GetAttributeValues": {Module: ygoModule, Version: ygoVersion,
		Reason: "it copies the element's attribute values into a new map (yxml.go) and changes no item of the document"},
	goldmarkModule + ".Markdown.Parser": {Module: goldmarkModule, Version: goldmarkVersion, Reason: "it answers the parser the Markdown was built with"},
	goldmarkModule + "/parser.Parser.Parse": {Module: goldmarkModule, Version: goldmarkVersion,
		Reason: "it parses the reader into a tree with the parsers and transformers registered with it",
		FollowedInterfaces: []string{
			goldmarkModule + "/parser.BlockParser", goldmarkModule + "/parser.InlineParser", goldmarkModule + "/parser.ASTTransformer",
			goldmarkModule + "/parser.ParagraphTransformer",
		}},
	goldmarkModule + "/parser.InlineParser.Parse": {Module: goldmarkModule, Version: goldmarkVersion,
		Reason: "the module calls it only on the goldmark parser a wrapper of its own holds: goldmark's raw-HTML parser (pmdoc's inlineRawHTMLParser, " +
			"emphasis.go, and rawHTMLParser, render_inline.go) and link parser (pmdoc's imageNesting, emphasis.go; mentions' rangedLinkParser, runes.go). " +
			"Each reads the reader it is handed, moving only it, builds its node, and changes only the parser context and the tree under the parent " +
			"(raw_html.go, link.go); the link parser's ProcessDelimiters runs the processors of the delimiters the context holds, which only goldmark's " +
			"own emphasis parser pushes there (emphasis.go), pmdoc's keeping its delimiters in a list of its own (delimiters.go)"},
	goldmarkModule + "/parser.ScanDelimiter": {Module: goldmarkModule, Version: goldmarkVersion,
		Reason: "it reads the line it is handed, asks the processor it is handed whether its first byte is a delimiter (IsDelimiter), and answers a " +
			"new delimiter that keeps the processor (delimiter.go); the module hands it pmdoc's tildeDelimiters alone (emphasis.go), whose methods the " +
			"walk enters as a handed value's"},
	goldmarkModule + "/parser.DelimiterProcessor.CanOpenCloser": {Module: goldmarkModule, Version: goldmarkVersion, Reason: goldmarkProcessorReason},
	goldmarkModule + "/parser.DelimiterProcessor.OnMatch":       {Module: goldmarkModule, Version: goldmarkVersion, Reason: goldmarkProcessorReason},
}

const (
	uuidModule      = "github.com/google/uuid"
	uuidVersion     = "v1.6.0"
	textModule      = "golang.org/x/text"
	textVersion     = "v0.45.0"
	goldmarkModule  = "github.com/yuin/goldmark"
	goldmarkVersion = "v1.8.6"
	oidcModule      = "github.com/coreos/go-oidc/v3"
	oidcVersion     = "v3.21.0"
	autheliaModule  = "authelia.com/provider/oauth2"
	autheliaVersion = "v0.3.3"
	oauth2Module    = "golang.org/x/oauth2"
	oauth2Version   = "v0.38.0"
	syncModule      = "golang.org/x/sync"
	syncVersion     = "v0.25.0"
	ygoModule       = "github.com/reearth/ygo"
	ygoVersion      = "v1.55.1-legion.28"
	joseModule      = "github.com/go-jose/go-jose/v4"
	joseVersion     = "v4.1.6"
	pgxModule       = "github.com/jackc/pgx/v5"
	pgxVersion      = "v5.13.0"

	grafanaAzureModule      = "github.com/grafana/ai-sdk/providers/azure"
	grafanaAzureVersion     = "v0.1.0-alpha.1"
	grafanaAnthropicModule  = "github.com/grafana/ai-sdk/providers/anthropic"
	grafanaAnthropicVersion = "v0.1.0-alpha.3"
	anthropicModule         = "github.com/anthropics/anthropic-sdk-go"
	anthropicVersion        = "v1.84.0"
)

const pgtypeCompositeReason = "it answers what the scanner read of the composite it holds (composite.go)"

var (
	goldmarkRead = ThirdPartyRead{Module: goldmarkModule, Version: goldmarkVersion,
		Reason: "it reads goldmark's tree, a segment of its source or a byte, and changes nothing"}
	goldmarkChange = ThirdPartyRead{Module: goldmarkModule, Version: goldmarkVersion,
		Reason: "it changes only the tree, the parser context or the reader the caller built, or visits a tree with the walker it is handed"}
	ygoRead = ThirdPartyRead{Module: ygoModule, Version: ygoVersion,
		Reason: "it encodes or decodes a buffer the caller holds, or reads an awareness's states under its in-process lock"}
)

const goldmarkProcessorReason = "the module calls it only on a delimiter of pmdoc's own list (delimiterList.advance, delimiters.go), which pmdoc's " +
	"emphasis and tilde parsers made with processors of its own (emphasisDelimiters, tildeDelimiters, emphasis.go), whose methods the walk enters " +
	"where parser.NewDelimiter and parser.ScanDelimiter are handed them; goldmark's own processors compare the two delimiters' characters, or " +
	"answer a new emphasis or strikethrough node (emphasis.go, strikethrough.go)"

var statusAnswerers = map[string]string{
	"api.refusalPair": "it answers the status the request's API version gives the code it is given (renderCode), so the code is the refusal",
	"api.renderCode": "it answers the status the version gives the code it is given, or the call's status for a code whose status is the call's, " +
		"and 500 INTERNAL for a code the version does not answer, which is no refusal",
}

var statusReaders = map[string]StatusReader{
	"net/http.Error":    {Argument: 2, Reason: "it writes its code argument as the status"},
	"net/http.Redirect": {Argument: 3, Reason: "it writes its code argument as the status"},
	"net/http.NotFound": {Argument: -1, Statuses: []int{404}, Reason: "it writes 404"},
	"net/http.ServeContent": {Argument: -1, Statuses: []int{412, 416}, Reason: "it answers a precondition the request's headers state with 412, and a range " +
		"it cannot serve with 416"},
	"net/http.ServeFile": {Argument: -1, Statuses: []int{412, 416}, Reason: "it answers a precondition the request's headers state with 412, and a range " +
		"it cannot serve with 416"},
	"net/http.ServeFileFS": {Argument: -1, Statuses: []int{412, 416}, Reason: "it answers a precondition the request's headers state with 412, and a range " +
		"it cannot serve with 416"},
}

var noStatus = map[string]string{
	"net/http.MaxBytesReader": "it bounds the body's reads: a read past the bound returns *http.MaxBytesError to its caller, and it writes no status",
	"net/http.NewResponseController": "it builds the controller over the ResponseWriter and writes nothing; each method is judged at its own call, " +
		"and a Hijack call is a status site of its own",
	"net/http.ResponseController.Flush":            "it sends what the writer holds, with 200 where no status was written yet, which is no refusal",
	"net/http.ResponseController.SetReadDeadline":  "it sets the connection's read deadline and writes nothing",
	"net/http.ResponseController.SetWriteDeadline": "it sets the connection's write deadline and writes nothing",
	"net/http.ResponseController.EnableFullDuplex": "it lets the handler read the body while it writes, and writes nothing",
}

var notFoundReads = map[string]string{
	"store.batchRow.Scan": "it answers pgx.ErrNoRows where the statement its caller queued with Queued.QueryRow returned no row " +
		"(writebatch.go): the not-found of that read of one row, its own, as pgx's Row.Scan answers it for a QueryRow",
	"api.server.loadAskFor": "an ask its request's caller does not see, which the hidden-target row marks on ctx (hidesID), answers pgx.ErrNoRows " +
		"in place of its read of the ask by its id: the not-found that read answers for an id no ask has, which the census counts at the read; " +
		"the judges read the ask through loadAsk and loadAskFor on the context the row's judge marks the same way (judgeSeenTarget, seenStepTarget)",
	"api.server.loadAskOwnerForTransition": "an ask ctx marks hidden (hidesID) answers pgx.ErrNoRows in place of its read of the ask's owner " +
		"by the ask's id (askOwnerForTransitionQuery): the not-found that read answers for an id no ask has, which the census counts at the read " +
		"and its same-read stop holds; on PUT /api/v2/asks/{id}/state the handler reads the ask through loadAsk by the same id on the same " +
		"context first, and the judge on the context judgeSeenTarget marks, each answering a marked id as this function does",
	"api.issueStatus": "an issue ctx marks as one its request's caller does not see (hidesIssue) answers pgx.ErrNoRows in place of its read " +
		"of the issue by its key (issueStatusStatement through read): the not-found that read answers for a key no issue has, which the census " +
		"counts at the read; only the hidden-target row marks an issue, for a comment's create (seenTargetRule), and its judge marks the " +
		"check's context the same way (judgeSeenTarget, seenStepTarget)",
}

var mappings = []Mapping{
	{In: handlerErrorName, Err: notFoundName, Code: "NOT_FOUND",
		Reason: "a read of one row that finds none, or a value use of pgx.ErrNoRows: the census counts each where it is made, a read's not-found " +
			"at the read and a value use in its function, which the route's judge reaches or a site stop pins"},
	{In: "api.writeExternalLinks", Err: pgErrorName, Constraint: "issue_external_links_url", Code: "EXTERNAL_LINK_TAKEN",
		Reason: "another issue's commit took a URL after refuseTakenExternalLinks read the links' owners in the write's read phase; the " +
			"function's site stop holds the refusal"},
	{In: "api.server.createProjectFrom", Err: pgErrorName, Constraint: "projects_pkey", Code: "PROJECT_EXISTS",
		Reason: "a create of the same key committed after heldProjectKeyRefusal read the projects row in the write's transaction; the function's " +
			"site stop holds the refusal"},
	{In: "api.server.createProjectFrom", Err: pgErrorName, Constraint: "project_rank_orders_pkey", Code: "PROJECT_EXISTS",
		Reason: "a delivery-rank setting of the key committed after heldProjectKeyRefusal read the project_rank_orders row in the write's " +
			"transaction; the function's site stop holds the refusal"},
}

var serveHTTP = map[SiteKey]string{}
