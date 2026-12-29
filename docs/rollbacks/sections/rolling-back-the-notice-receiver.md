# Rolling back the notice receiver

Deploy Dispatch's notice receiver before relying on the daemon's queued-notice sending path where the deployment can order them.
There is no startup probe or fleet floor.

The daemon sends queued notices, status reasons and row-based reassert fences to `POST /api/v2/issues/{key}/notice-comments`.
It retains the same raw row, creation time, marker and `legion-<PROJECT>-outbox-<row>` HTTP key when a receiver does not serve that route.
It never falls back to an ordinary comment or message write.
A retained status reason delays later status rows of that issue; a standalone retained notice delays no other lane.
A mixed receiver fleet can therefore delay these writes without losing their text.

The router's `404 NO_ROUTE` and the decoder's `400 NOTICE_ARTIFACT_REFUSAL_INVALID` claim no request key.
A `500 NOTICE_RENDER_FAILED` before writing releases its key.
Those requests can succeed under the same key as soon as their cause is fixed.
Every caller but the daemon of the issue's project is refused before a key is claimed, so none of those refusals is stored.
Keys belong to a person: a later refusal would let another session of the daemon's person read the kept answer, or leave a refusal under the daemon's key.
A refusal that the keyed handler stores, such as a `403 ACTOR_SESSION_MISMATCH`, keeps answering that refusal until 24 hours after the key was created.
Changing from the former ordinary-comment or message route can separately answer `422 KEY_REUSED` for up to 24 hours when the key holds no visible post.
Do not replace the row or key to avoid that wait: marker recovery first finds a committed earlier post without creating a duplicate.

Rolling Dispatch back removes availability of the new route but requires no database change.
Already stored escaped comments remain inert and readable by the earlier receiver.
The earlier receiver's search is the exception: it ranks a block by its whole text, so a stored notice with one very long block can make a whole search page fail there.
To end that failure, deploy a Dispatch with this change again.
The daemon can still shorten or delete one that exceeds the ordinary limits: an edit keeps those limits, and a deletion has no body-size bound.

Rolling the daemon back to a comment-posting build without the notice route restores ordinary comment sending and its size-refusal risk for enlarged queued bodies.
That build still finds stored notices in both comment and message events.
Its changed route can meet `422 KEY_REUSED` until the original key expires, delaying the notice and, for a status reason, that issue's later status rows.
No removed row can be reconstructed from a notice the earlier daemon already dropped.

The earlier message-to-comment release's rollback floor and its account of second copies as messages remain unchanged.
The notice route adds no migration to remove.
