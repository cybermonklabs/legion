-- packages/envoy/internal/cipher/store/migrations/0075_oauth_actor_bindings_holder.up.sql
-- The principal the registration took the session name for (oauthstore.Store.RegisterActorBinding's
-- holder). A reservation pass gives the hold of a name a live actor binding holds no expiry again
-- only where that principal still holds it, so a hold another principal took while this one had an
-- expiry, or after it lapsed, keeps its own expiry and lapses in time. Every registration writes
-- it, an exact retry among them, so a binding an earlier build registered names its holder from
-- its next registration.
-- A row written before this column takes the principal of a hold of its name with no expiry, which
-- only a registration or a configuration that fixes the name makes. A hold with an expiry is not
-- the registration's to claim, so such a row names no holder, and no pass restores its hold until
-- a registration names one.
alter table oauth_actor_bindings add column holder text;
update oauth_actor_bindings actor set holder = hold.principal
from oauth_session_bindings hold
where hold.session = actor.session and actor.ended_at is null and hold.expires_at = 'infinity'::timestamptz;
