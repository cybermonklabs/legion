-- packages/envoy/internal/cipher/store/migrations/0075_oauth_actor_bindings_holder.up.sql
-- The principal the registration took the session name for (oauthstore.Store.RegisterActorBinding's
-- holder). A reservation pass gives the hold of a name a live actor binding holds no expiry again
-- only where that principal still holds it, so a hold another principal took while this one had an
-- expiry, or after it lapsed, keeps its own expiry and lapses in time. Every registration writes
-- it, an exact retry among them, so a binding an earlier build registered names its holder from
-- its next registration.
-- A row written before this column names no holder, and nothing here guesses one. A hold with no
-- expiry does not say that this binding's registration took it: a pass of a broker from before the
-- rule above can give the registration's hold an expiry, and once that hold lapses or the sweep
-- deletes it, a broker whose settings fix the same name for another principal takes it with no
-- expiry. A holder read from such a hold would name that other principal, and the pass would then
-- make its hold permanent, which is what the column exists to stop. So no pass gives such a row's
-- hold back its lack of an expiry until its registrar registers the same generation and key again,
-- which takes the name with no expiry itself.
alter table oauth_actor_bindings add column holder text;
update oauth_actor_bindings actor set holder = hold.principal
from oauth_session_bindings hold
where hold.session = actor.session and actor.ended_at is null and hold.expires_at = 'infinity'::timestamptz;
