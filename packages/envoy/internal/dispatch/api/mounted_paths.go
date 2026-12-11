package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var documentSocketPath = routing.Mount(routing.RouterMux, http.MethodGet, "/ws/doc/{room}", "Opens a document room WebSocket when the document service supports it.")

// The document room's read-only follower route (docs.Service.ServeFollowHTTP). Append
// DOCUMENT_FOLLOW_SOCKET_SUFFIX (/follow) to the editing socket's path, keeping its query and
// token. A follower receives live edits, but admission is always read-only and every token answer
// has Hocuspocus scope DOCUMENT_FOLLOW_SOCKET_SCOPE (readonly). The provider drops its document
// updates; it contributes no editor, edit attribution or open composer. The room and connection
// caps, credential rechecks, process header and other document-socket rules apply to both routes.
// A follower that starts editing must close and open the editing route instead. No HTTP 101 means
// that process admitted no follower; a client writes nothing through a socket opened to follow.
var documentFollowSocketPath = routing.Mount(routing.RouterMux, http.MethodGet, "/ws/doc/{room}"+contracts.DocumentFollowSocketSuffix, "Opens a read-only document follower WebSocket when the document service supports it.")

// A document subscription names {"kind":"document","artifact_id":"<document uuid>"} and takes no
// resume. It starts with {"type":"document_start","sub":"<sub>","token":"sha256:<64 hex>",
// "unsettled":false,"version":3,"editors":0}. Later document frames carry the same members when
// token or editors changes; a settlement moving only version or unsettled sends none. The token,
// version and unsettled are the text read's values; version is null with no stored version.
// Editors counts distinct actors with a joined, writable editing socket across processes, not
// sockets or followers, and is null while an earlier live build reports no editors.
// docs/editor_presence.go writes each process's actors to document_room_editors, heartbeats every
// 5 s and counts rows seen within 15 s of the database clock. Graceful shutdown deletes its rows;
// a killed process's rows stop counting after 15 s and are pruned after 10 minutes.
//
// A process shares one watch per watched document (startDocumentView), stopping it with its last
// subscription. Document and editor notices and a listener reconnect wake it; it also reads every
// 5 s, coalescing wakes for 50 ms. The timed reread renders only when the stored stamp or this
// process's resident room changed. A slow socket gets the newest state, not a queue of old counts;
// a wake makes an unsent state stale until the next read. Changes reach a healthy subscriber
// within 2 s; a lost notice, or an earlier build's process joining or leaving the registry, which
// sends no notice, waits up to 5 s plus one read. A killed process's editors leave within 20 s.
// A reconnect subscribes again for a new start rather than resuming.
//
// Access is the text read's (textDocument), with no additional scope. LIVE_DOCUMENT_REFUSAL_CODES
// lists INVALID_FRAME, ARTIFACT_NOT_FOUND, NOT_DOCUMENT, DOC_SERVICE_UNAVAILABLE,
// DOCUMENT_UNLOADABLE, DOC_NEWER_CONTENT, DOC_SCHEMA and INTERNAL. A missing artifact_id, a
// session_id, project, window, query or at beside it, or a non-null resume, is INVALID_FRAME.
// An id that is not a document artifact is ARTIFACT_NOT_FOUND or NOT_DOCUMENT. A confirmed
// deletion or change to a non-document ends a started subscription with that refusal, even after
// a lost notice. Other failed rereads are logged and send no frame; the next wake reads again.
// The socket's TOO_MANY_SUBSCRIPTIONS bound still applies.
var liveSocketPath = routing.Mount(routing.RouterMux, http.MethodGet, liveSocketPattern, "Opens a WebSocket for live Dispatch delivery, events, agent and document subscriptions.")
