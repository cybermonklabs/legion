# Rolling back the notice receiver

Deploy Dispatch's notice receiver before relying on the daemon's queued-notice sending path where the deployment can order them.
This orders deployments, not source merges or acceptance.
There is no startup probe or fleet floor.

The repaired daemon sends queued notices, status reasons and row-based reassert fences to `POST /api/v2/issues/{key}/notice-comments`.
It retains the same raw row, creation time, marker and `legion-<PROJECT>-outbox-<row>` HTTP key when a receiver does not serve that route.
It never falls back to an ordinary comment or message write.
A retained status reason delays later status rows of that issue; a standalone retained notice delays no other lane.
A mixed receiver fleet can therefore delay these writes without losing their text.

The router's `404 NO_ROUTE` and the decoder's `400 NOTICE_ARTIFACT_REFUSAL_INVALID` claim no request key.
A `500 NOTICE_RENDER_FAILED` before writing releases its key.
Those requests can succeed under the same key as soon as their cause is fixed.
A refusal that the keyed handler stores, such as a `403 PROJECT_SCOPE` produced after key claim, keeps answering that refusal until 24 hours after the key was created.
Changing from the former ordinary-comment or message route can separately answer `422 KEY_REUSED` for up to 24 hours.
Do not replace the row or key to avoid that wait: marker recovery first finds a committed earlier post without creating a duplicate.

Rolling Dispatch back removes availability of the new route but requires no database change.
Already stored escaped comments remain inert and readable by the earlier receiver.
The enlarged comment's daemon author cannot edit it through an earlier receiver when its submitted source exceeds that receiver's ordinary limits; the correction waits for a compatible receiver.
Deletion remains author-only and has no body-size bound.

Rolling the daemon back to a comment-posting build without this repair restores ordinary comment sending and its size-refusal risk for enlarged queued bodies.
That build still finds stored notices in both comment and message events.
Its changed route can meet `422 KEY_REUSED` until the original key expires, delaying the notice and, for a status reason, that issue's later status rows.
No removed row can be reconstructed from a notice the earlier daemon already dropped.

The earlier message-to-comment release's rollback floor and its account of second copies as messages remain unchanged.
This repair adds no migration, durable payload member, prepared body or renderer identity to remove.
