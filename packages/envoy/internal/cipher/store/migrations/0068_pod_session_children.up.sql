-- A child session of a session pod: an Oh My Pi the pod's agent starts (a subagent's process, an
-- `omp -p` review) is a session of its own, whose id no registrar registered. The token exchange
-- admits the pod's trade under such a name while the pod holds a live registration of its own
-- session that names no key, as a session watch registers a session pod's one session, and only
-- for a name shaped as Oh My Pi mints a session id (a lowercase UUID) that no registrar has bound,
-- no registration names and no principal holds (oauthstore.Store.PodSessionChild). The first such
-- trade binds the name here to that registration's registrar, as any first registration does, and
-- records the pod it is a child of, the session it is a child of and the pod's principal, so the
-- name is that pod's for good: no other pod trades under it, and the pod trades under it only
-- while its registration of that session is live. A child writes no row of oauth_pod_sessions.
alter table pod_session_registrars add column child_pod_uid text;
alter table pod_session_registrars add column parent_session text;
alter table pod_session_registrars add column child_principal text;
alter table pod_session_registrars add constraint pod_session_registrars_child
	check ((child_pod_uid is null) = (parent_session is null) and (child_pod_uid is null) = (child_principal is null));

-- A registration of a child's name, of any pod, makes its binding an ordinary one: the
-- registration alone then decides which pods write under it, and the child's own pod no longer
-- trades under it unless the registration is of that pod. Any write of oauth_pod_sessions is a
-- registrar's (a registration, a renewal or a release), since a child writes none, so a trigger on
-- that table clears the marks. A trigger rather than the registration's own statement, so a write
-- by a broker replica of a build before this migration, which knows nothing of the marks, clears
-- them too while the broker rolls: otherwise that registration would lapse and be swept and leave
-- the stale marks to admit the child again. Where it clears marks it also deletes the name's claim
-- (oauth_session_bindings) if the child's principal holds it, so the registered pod's first trade
-- claims the name whatever account it runs as, and a pod that bound another pod's id as its child
-- before that pod was registered cannot keep it from that pod; a claim another principal holds is
-- left as it is. It locks the binding row first, as a child's trade holds a share lock on it until
-- that trade commits (oauthstore.Store.PodSessionChild), so it frees the claim the trade wrote
-- rather than one the trade then writes again. The sweep's delete clears nothing, and needs not.
create function pod_session_registrars_clear_child() returns trigger language plpgsql as $$
declare
	held_by text;
begin
	select child_principal into held_by from pod_session_registrars
		where session_name = new.session and child_pod_uid is not null for update;
	if found then
		update pod_session_registrars set child_pod_uid = null, parent_session = null, child_principal = null
			where session_name = new.session;
		delete from oauth_session_bindings where session = new.session and principal = held_by;
	end if;
	return null;
end;
$$;
create trigger oauth_pod_sessions_clear_child after insert or update of session, registrar, expires_at, released_at
	on oauth_pod_sessions for each row execute function pod_session_registrars_clear_child();
