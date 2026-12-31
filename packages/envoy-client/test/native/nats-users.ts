import grants from "../../../contracts/fixtures/native-session-grant.json";

export interface Grant {
  readonly publish: readonly string[];
  readonly subscribe: readonly string[];
  readonly publish_deny?: readonly string[];
  readonly subscribe_deny?: readonly string[];
}

/** A user whose password is its name, with `grant` for the session and context that `owner` names. */
export function userOf(
  name: string,
  grant: Grant,
  owner: { readonly session: string; readonly context: string } = { session: "", context: "" }
): string {
  const list = (subjects: readonly string[] = []) =>
    JSON.stringify(
      subjects.map((subject) =>
        subject
          .replaceAll(grants.session_id, owner.session)
          .replaceAll(grants.context_id, owner.context)
      )
    );
  return `{ user: "${name}", password: "${name}", permissions: {
    publish: { allow: ${list(grant.publish)}, deny: ${list(grant.publish_deny)} }
    subscribe: { allow: ${list(grant.subscribe)}, deny: ${list(grant.subscribe_deny)} }
  } }`;
}
