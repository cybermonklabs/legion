import { PROJECT_KEY_PATTERN } from "./dispatch-tools-constants";
import { contextId, type EnvoyContextAuthority, isContextOwner } from "./envoy-native-context";
import { JSON_SEQUENCE_MAX } from "./envoy-native-frames";
import { ENVOY_VISIBLE_ASCII_PATTERN } from "./envoy-native-records";
import { isWholeNumber, readNativeJson } from "./envoy-native-text";
import { GITHUB_TOPIC_PREFIX } from "./subject";

/**
 * The fields of a session's token answer that Envoy's native library reads, their codec, and the
 * scope predicate that reads them: the admission profile its host picks a transport by; the
 * canonical scope, `read_only`, projects, owner and binding generation that the session's context
 * id binds (`contextId`); and `approve_only`, which the context id does not bind. The predicate
 * (`scopePermits`) says which copies a token of that scope, `read_only`, `approve_only` and
 * projects permits. The Go twins are `native.TokenAnswer` and `native.ScopePermits` in
 * packages/envoy/listenerwire/native (tokenanswer.go and scopepermits.go),
 * scripts/gen-go-envoy-native-token.ts writes the bounds and words below into token_generated.go
 * there, and fixtures/envoy-native/token-answer.json and scope-permits.json are the vector sets
 * both run.
 *
 * The answer is one JSON object, fields in this order: `admission_profile` and
 * `admission_profile_version`, the profile's name and version, each visible ASCII; `scope`, the
 * canonical scope, visible ASCII; `read_only`;
 * `approve_only`, true for the token the broker mints for a person's approve grant, which the
 * verifier reads as approve-only (`ciphertoken.Caller.ApproveOnly`); `projects`, project keys
 * each once and in bytewise order, empty for a token of no project; `owner`, the session's owner
 * (`isContextOwner`), left out where the session has none; and `binding_generation`, the session's
 * binding generation, a whole number from 0 to JSON_SEQUENCE_MAX, 0 where it has no binding, in
 * every answer. Its strings are written as `JSON.stringify` writes them. The decoder reads the
 * fields, writes them again and takes the text only when it is what it wrote, so white space,
 * another field order, a field twice, an unknown field, an escape or a number spelling the writer
 * does not write, an unsorted list and a project named twice are each refused, and one answer has
 * one text: an answer with no `binding_generation`, and one with `"owner":""`, are refused.
 */

/** The bound of each text field of a token answer, in bytes. */
export const TOKEN_ANSWER_LIMITS = {
  /** The profile name and version a token answer carries are visible ASCII of at most 64 bytes
   *  each. A transfer state names its target profile's version by digest, so it bounds neither. */
  admission_profile: 64,
  admission_profile_version: 64,
  /** A canonical scope is one word. The bound is the profile's own, beside it: the broker's
   *  project scopes (`ProjectScope*` in packages/envoy/internal/cipher/oauthwire) are 11 bytes at
   *  the longest. */
  scope: 64,
} as const;

/** The project scope words `scopePermits` knows: the broker's `ProjectScope*` in
 *  packages/envoy/internal/cipher/oauthwire/oauthwire.go, word for word, which the native
 *  package's test compares with the Go constants generated from this list. */
export const PROJECT_SCOPES = [
  "named",
  "person",
  "none",
  "results",
  "public",
  "read-named",
  "read-person",
  "read-none",
  "consented",
] as const;
export type ProjectScope = (typeof PROJECT_SCOPES)[number];

/** The visibilities of a project that Dispatch's project record names (`projects.visibility`). */
export const PROJECT_VISIBILITIES = ["public", "private"] as const;
/** The visibility of a copy's origin project: one Dispatch's project record names, or `unknown`
 *  where the caller holds no record of it, which permits no more than `private` does. Go's
 *  `native.ProjectVisibility` writes `unknown` as its zero value. */
export type ProjectVisibility = (typeof PROJECT_VISIBILITIES)[number] | "unknown";

export interface TokenAnswer {
  readonly admission_profile: string;
  readonly admission_profile_version: string;
  readonly scope: string;
  readonly read_only: boolean;
  readonly approve_only: boolean;
  /** The token's project keys, each once and in bytewise order. */
  readonly projects: readonly string[];
  /** The session's owner, absent where it has none. */
  readonly owner?: string;
  /** The session's binding generation, 0 where it has no binding. */
  readonly binding_generation: number;
}

/** Whether `value` is visible ASCII of at most `max` bytes, which is its length in characters. */
function isVisibleText(value: unknown, max: number): value is string {
  return (
    typeof value === "string" && value.length <= max && ENVOY_VISIBLE_ASCII_PATTERN.test(value)
  );
}

/** Whether `value` is a list of project keys, each once and in bytewise order. A project key is
 *  ASCII, so the order of its UTF-16 units is its bytes' order. */
function isProjectList(value: unknown): value is string[] {
  if (!Array.isArray(value)) return false;
  return value.every(
    (project, i) =>
      typeof project === "string" &&
      PROJECT_KEY_PATTERN.test(project) &&
      (i === 0 || (value[i - 1] as string) < project)
  );
}

/** The text of `answer`, whatever its values: a fresh object in the wire's field order, which
 *  `JSON.stringify` writes in the order its keys were made. An `owner` of `""` is written, so that
 *  the decoder refuses it, never dropped. */
function writeTokenAnswer(answer: TokenAnswer): string {
  return JSON.stringify({
    admission_profile: answer.admission_profile,
    admission_profile_version: answer.admission_profile_version,
    scope: answer.scope,
    read_only: answer.read_only,
    approve_only: answer.approve_only,
    projects: answer.projects,
    ...(answer.owner === undefined ? {} : { owner: answer.owner }),
    binding_generation: answer.binding_generation,
  });
}

/** The JSON text of `answer`, which `decodeTokenAnswer` takes back. Throws a TypeError for an
 *  answer the decoder refuses, an unsorted project list among them. */
export function encodeTokenAnswer(answer: TokenAnswer): string {
  const text = writeTokenAnswer(answer);
  if (decodeTokenAnswer(text) === undefined) throw new TypeError(`not a token answer: ${text}`);
  return text;
}

/**
 * The answer `text` holds, or undefined for one the library must not act on: text
 * `readNativeJson` refuses, not a JSON object, a missing or malformed field, a profile, version or
 * scope that is not visible ASCII within its bound, a project that is no project key, a project
 * list out of bytewise order or naming a project twice, an owner that is no session owner, a
 * binding generation that is no whole number from 0 to JSON_SEQUENCE_MAX, or any text but the one
 * `encodeTokenAnswer` writes for what it holds.
 */
export function decodeTokenAnswer(text: string): TokenAnswer | undefined {
  let value: unknown;
  try {
    value = readNativeJson(text);
  } catch {
    return undefined;
  }
  if (typeof value !== "object" || value === null || Array.isArray(value)) return undefined;
  const fields = value as Record<string, unknown>;
  const { admission_profile: profile, admission_profile_version: version, scope } = fields;
  const { read_only: readOnly, approve_only: approveOnly, projects } = fields;
  const { owner, binding_generation: generation } = fields;
  if (
    !isVisibleText(profile, TOKEN_ANSWER_LIMITS.admission_profile) ||
    !isVisibleText(version, TOKEN_ANSWER_LIMITS.admission_profile_version) ||
    !isVisibleText(scope, TOKEN_ANSWER_LIMITS.scope) ||
    typeof readOnly !== "boolean" ||
    typeof approveOnly !== "boolean" ||
    !isProjectList(projects) ||
    (owner !== undefined && !isContextOwner(owner)) ||
    !isWholeNumber(generation, JSON_SEQUENCE_MAX)
  ) {
    return undefined;
  }
  const answer: TokenAnswer = {
    admission_profile: profile,
    admission_profile_version: version,
    scope,
    read_only: readOnly,
    approve_only: approveOnly,
    projects,
    ...(owner === undefined ? {} : { owner }),
    binding_generation: generation,
  };
  return writeTokenAnswer(answer) === text ? answer : undefined;
}

/** The authority `answer`'s context id binds: its scope, `read_only`, projects, owner (`""` where
 *  it names none) and binding generation. The one place a token answer, or a registration's wire
 *  authority that copies its fields (`catchupRequestAuthority`), becomes an authority; the Go twin
 *  is `native.TokenAnswer.Authority`. */
export function tokenAnswerAuthority(
  answer: Pick<TokenAnswer, "scope" | "read_only" | "projects" | "owner" | "binding_generation">
): EnvoyContextAuthority {
  return {
    scope: answer.scope,
    read_only: answer.read_only,
    projects: answer.projects,
    owner: answer.owner ?? "",
    binding_generation: answer.binding_generation,
  };
}

/** The id of the authorization context `answer` gives session `sid`: `contextId` of its authority
 *  (`tokenAnswerAuthority`). `approve_only` is no input of it. The Go twin is
 *  `native.TokenAnswer.ContextID`. */
export function tokenAnswerContextId(answer: TokenAnswer, sid: string): string {
  return contextId(sid, tokenAnswerAuthority(answer));
}

/** Whether each project scope word permits any copy, which the predicate's rules below give it; a
 *  word added to `PROJECT_SCOPES` does not compile until it is given one here. */
const SCOPE_PERMITS_ANY: Readonly<Record<ProjectScope, boolean>> = {
  named: true,
  person: true,
  none: false,
  results: false,
  public: true,
  "read-named": false,
  "read-person": false,
  "read-none": false,
  consented: true,
};

/**
 * Whether a token of `scope`, `readOnly`, `approveOnly` and `projects` permits a copy whose origin
 * is project `originProject`, "" for a copy of no project, on subject `originSubject`, with that
 * project's visibility `originVisibility`. The Go twin is `native.ScopePermits`, and
 * fixtures/envoy-native/scope-permits.json holds both to the same answers.
 *
 * - A read-only or approve-only token permits nothing, and so do the scopes `none`, `results`,
 *   `read-none`, `read-named` and `read-person` and a scope outside `PROJECT_SCOPES`, a copy of no
 *   project included. No Envoy verifier accepts such a token as a session's, so one that reaches
 *   the predicate anyway opens nothing.
 * - `person`, `consented` and `named` permit a copy of no project and a copy of a project in
 *   `projects`, so `named` with no project permits only the first.
 * - `public` permits those too, and a copy of a project outside `projects` whose visibility is
 *   `public`. A `private` or `unknown` visibility permits nothing beyond `projects`.
 *
 * A copy of no project whose subject is in the GitHub family (`GITHUB_TOPIC_PREFIX`) is not
 * permitted: a GitHub copy's repository authority is a check its caller keeps, which calls this
 * predicate with each project the authority in force names and that project's visibility. Every
 * other copy of no project is direct mail. `projects` may be in any order.
 */
export function scopePermits(
  scope: string,
  readOnly: boolean,
  approveOnly: boolean,
  projects: readonly string[],
  originProject: string,
  originSubject: string,
  originVisibility: ProjectVisibility
): boolean {
  // Object.hasOwn, so that a scope such as "constructor" reads no inherited property.
  if (readOnly || approveOnly || !Object.hasOwn(SCOPE_PERMITS_ANY, scope)) return false;
  if (!SCOPE_PERMITS_ANY[scope as ProjectScope]) return false;
  if (originProject === "") return !originSubject.startsWith(GITHUB_TOPIC_PREFIX);
  return projects.includes(originProject) || (scope === "public" && originVisibility === "public");
}

/** `scopePermits` of `answer`'s scope, `read_only`, `approve_only` and projects. The Go twin is
 *  `native.TokenAnswer.ScopePermits`. */
export function tokenAnswerScopePermits(
  answer: TokenAnswer,
  originProject: string,
  originSubject: string,
  originVisibility: ProjectVisibility
): boolean {
  return scopePermits(
    answer.scope,
    answer.read_only,
    answer.approve_only,
    answer.projects,
    originProject,
    originSubject,
    originVisibility
  );
}
