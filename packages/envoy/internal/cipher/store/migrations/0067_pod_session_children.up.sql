-- A child session of a session pod: an Oh My Pi the pod's agent starts (a subagent's process, an
-- `omp -p` review) is a session of its own, whose id no registrar registered. The token exchange
-- admits the pod's trade under such a name while the pod holds a live registration of its own
-- session that names no key, as a session watch registers a session pod's one session, and only
-- for a name shaped as Oh My Pi mints a session id (a lowercase UUID) that no registrar has bound
-- and no principal holds (oauthstore.Store.PodSessionChild). The first such trade binds the name
-- here to that registration's registrar, as any first registration does, and records the pod it
-- is a child of and the session it is a child of, so the name is that
-- pod's for good: no other pod trades under it, and the pod trades under it only while its
-- registration of that session is live. A child writes no row of oauth_pod_sessions.
--
-- A registrar's own registration of the name, of any pod, makes it an ordinary binding again
-- (oauthstore.Store.RegisterPodSession clears both columns). A broker of an older build reads a
-- child's binding as an ordinary binding with no registration and refuses the child's trade
-- pod_session_not_registered, so a rollback ends child sessions and admits nothing more.
alter table pod_session_registrars add column child_pod_uid text;
alter table pod_session_registrars add column parent_session text;
alter table pod_session_registrars add constraint pod_session_registrars_child check ((child_pod_uid is null) = (parent_session is null));
