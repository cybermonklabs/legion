package conversations

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const WriteRecipientAnswerDescription = "The optional write_recipients member names receiving people, sessions and addressed roles. " +
	"It is a write-time routing snapshot, not a delivery receipt. " +
	"It leaves out the events of a project that the caller does not see. The report of an unsubscribe request is the exception: it names its own event. " +
	"It leaves out each session, and each role of a project, that the caller does not see. " +
	"One that the caller's own comment or message is addressed to stays, with the state of its delivery. " +
	"For a role of a project that the caller does not see, that state is queued, whether or not a session holds the role. " +
	"The exception is the caller's own post to a Legion role of a project that the caller's person does not see or that nobody made, outside that project: " +
	"an attempt that failed with the answer that no session holds the role, and reached no session, stays failed. " +
	"No session_id names a session that the caller does not see, and a role on the route that such a session holds reads as one that nobody holds. " +
	"For a limited member the snapshot names only people visible on items in the event's project. An inbox subscription alone does not make a person visible. " +
	"An event-bearing write by a limited member never claims the audience is complete. " +
	"An event or a recipient that is left out does not change known, so a known empty audience does not say that nobody receives the event. " +
	"Unknown and absent audiences never mean nobody. Claims and routes can change before publication, whose record remains authoritative. " +
	"For an array or bodiless success, Prefer: " + core.RecipientPreference + " requests an object with value holding the original answer and optional write_recipients beside it. " +
	"A negotiated bodiless 204 becomes 200 with value null. Without that preference, the original array or 204 is unchanged. " +
	"Preference changes neither the write's idempotency identity nor its canonical recovery answer."
