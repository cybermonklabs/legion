-- packages/envoy/internal/cipher/store/migrations/0074_oauth_session_bindings_pane.up.sql
-- Whether a session name's holder last claimed it through a pane's trade (oauthstore.ExchangeClaim
-- Pane). A pane's trade takes a name from another machine of the pane's person only while this is
-- true, so a name that machine's principal holds through any other trade, a pod's among them,
-- stays with it. Each claim that makes or keeps its own principal the holder writes it: true for
-- a pane's trade, false for every other. A write under the name that leaves another holder in
-- place, an actor's or an enrolled key's, leaves it as it is.
-- A row written before this column is held through a pane's trade where its principal is the
-- machine pane_session_registrars binds the name to, since before 0073 only that machine
-- registered the name's panes, and where no pod-session registration binds the name
-- (pod_session_registrars).
alter table oauth_session_bindings add column pane boolean not null default false;
update oauth_session_bindings binding set pane = true
from pane_session_registrars registrar
where registrar.session_name = binding.session and registrar.machine = binding.principal
	and not exists (select from pod_session_registrars pod where pod.session_name = binding.session);
