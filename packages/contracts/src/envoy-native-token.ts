import { PROJECT_KEY_PATTERN } from "./dispatch-tools-constants";
import {
  contextId,
  type EnvoyContextAuthority,
  isContextOwner,
  isOnBehalfOf,
  ON_BEHALF_OF_RULE,
  TOKEN_ANSWER_ON_BEHALF_OF_MAX_BYTES,
  TOKEN_MEMBERS,
  type TokenMember,
} from "./envoy-native-context";
import { RecordReader } from "./envoy-native-record-reader";
import { ENVOY_VISIBLE_ASCII_PATTERN } from "./envoy-native-records";
import { type NativeJsonSource, readNativeJson } from "./envoy-native-text";

/** The bound of each text field of a token answer, in bytes. */
export const TOKEN_ANSWER_LIMITS = {
  scope: 64,
  on_behalf_of: TOKEN_ANSWER_ON_BEHALF_OF_MAX_BYTES,
} as const;

/**
 * The authority of a session's token: the object that the broker writes into the token's answer and
 * into its introspection. Its context id hashes all of it but `approve_only`.
 *
 * Its text is one JSON object with no white space, with the members in the order below. One
 * authority has one text.
 *
 * `projects` holds the token's project keys, each once and in the order of their bytes. `owner` is
 * absent where the session has none, and `binding_generation` is 0 where it has no binding.
 *
 * `on_behalf_of` is who stands behind the token: `person:<person>`, `service:<service>`,
 * `consented:<person>:<sign-in>`, or `<kind>:<identity>` for a program that sends as itself. It is one
 * opaque text, which a reader only compares, and personal data, which no log line, metric or error
 * holds.
 *
 * `member` says whether the person behind the token sees every public project (`full`) or only the
 * projects that name them (`limited`). It is absent where the token's request did not ask for it or
 * where nobody can tell, and a reader then takes the person for limited. The word is no proof, since a
 * person can become limited while the token lives. Where the token names a person, nobody acts on `full`
 * before a sign-in at the hub has compared it with what the auth service finds about the person then, and
 * whoever takes it straight from the check of a token compares it himself. A token that names no person
 * keeps its word until it expires.
 */
export interface TokenAnswer {
  readonly scope: string;
  readonly read_only: boolean;
  readonly approve_only: boolean;
  readonly projects: readonly string[];
  readonly owner?: string;
  readonly binding_generation: number;
  readonly on_behalf_of: string;
  readonly member?: TokenMember;
}

export function readProjectKeys(
  r: RecordReader,
  name: string,
  max = Number.POSITIVE_INFINITY
): string[] {
  const projects = r.array(name);
  if (projects.length > max) r.fail(`${name} holds more than ${max} keys`);
  const keys = projects.map((project) =>
    typeof project === "string" && PROJECT_KEY_PATTERN.test(project)
      ? project
      : r.fail(`${name} holds no project key`)
  );
  if (keys.some((key, i) => i > 0 && (keys[i - 1] as string) >= key)) {
    r.fail(`${name} is not sorted and unique`);
  }
  return keys;
}

export function readTokenAnswer(r: RecordReader): TokenAnswer {
  r.keys(
    ["scope", "read_only", "approve_only", "projects", "binding_generation", "on_behalf_of"],
    ["owner", "member"]
  );
  return {
    scope: r.matching(
      "scope",
      (value) =>
        value.length <= TOKEN_ANSWER_LIMITS.scope && ENVOY_VISIBLE_ASCII_PATTERN.test(value),
      "a canonical scope"
    ),
    read_only: r.boolean("read_only"),
    approve_only: r.boolean("approve_only"),
    projects: readProjectKeys(r, "projects"),
    ...(r.has("owner") ? { owner: r.matching("owner", isContextOwner, "a session's owner") } : {}),
    binding_generation: r.integer("binding_generation"),
    on_behalf_of: r.matching("on_behalf_of", isOnBehalfOf, ON_BEHALF_OF_RULE),
    ...(r.has("member") ? { member: r.oneOf("member", TOKEN_MEMBERS) } : {}),
  };
}

function writeTokenAnswer(answer: TokenAnswer): string {
  return JSON.stringify({
    scope: answer.scope,
    read_only: answer.read_only,
    approve_only: answer.approve_only,
    projects: answer.projects,
    ...(answer.owner === undefined ? {} : { owner: answer.owner }),
    binding_generation: answer.binding_generation,
    on_behalf_of: answer.on_behalf_of,
    ...(answer.member === undefined ? {} : { member: answer.member }),
  });
}

/** The text of `answer`, which `decodeTokenAnswer` takes back. Throws a TypeError that names the rule
 *  for an answer that the decoder refuses, an unsorted project list among them. */
export function encodeTokenAnswer(answer: TokenAnswer): string {
  const text = writeTokenAnswer(answer);
  try {
    readTokenAnswer(RecordReader.parse("token answer", text));
  } catch (error) {
    throw new TypeError((error as Error).message);
  }
  return text;
}

/** The authority that `text` holds, or undefined for a missing, unknown or malformed member and for
 *  any text but the one that `encodeTokenAnswer` writes for what it holds. It reads the object where
 *  it stands alone; `decodeSignInAuthority` reads it inside the answer to a sign-in. */
export function decodeTokenAnswer(text: string): TokenAnswer | undefined {
  let answer: TokenAnswer;
  try {
    answer = readTokenAnswer(RecordReader.parse("token answer", text));
  } catch {
    return undefined;
  }
  return writeTokenAnswer(answer) === text ? answer : undefined;
}

/** The authority that the text of the auth service's answer to a sign-in holds in its member
 *  `authority`, read by its values: how that text escapes a name such as `a&b@example.com`, and its
 *  white space and order, are the matter of the program that wrote it. Undefined where the answer has
 *  no authority, or one with a missing, unknown, doubled or malformed member. */
export function decodeSignInAuthority(answer: string): TokenAnswer | undefined {
  const sources = new WeakMap<object, NativeJsonSource>();
  try {
    const { authority } = readNativeJson(answer, sources) as { readonly authority: object };
    if (sources.get(authority)?.doubled) return undefined;
    return readTokenAnswer(RecordReader.of("sign-in authority", authority));
  } catch {
    return undefined;
  }
}

/** The part of `answer` that a context id binds. */
export function tokenAnswerAuthority(answer: TokenAnswer): EnvoyContextAuthority {
  return {
    scope: answer.scope,
    read_only: answer.read_only,
    projects: answer.projects,
    owner: answer.owner ?? "",
    binding_generation: answer.binding_generation,
    on_behalf_of: answer.on_behalf_of,
    member: answer.member ?? "",
  };
}

/** The id of the authorization context that `answer` gives session `sid`. `approve_only` is no input
 *  of it. */
export function tokenAnswerContextId(answer: TokenAnswer, sid: string): string {
  return contextId(sid, tokenAnswerAuthority(answer));
}
