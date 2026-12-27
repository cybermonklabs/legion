import { PROJECT_KEY_PATTERN } from "./dispatch-tools-constants";
import { contextId, type EnvoyContextAuthority, isContextOwner } from "./envoy-native-context";
import { RecordReader } from "./envoy-native-record-reader";
import { ENVOY_VISIBLE_ASCII_PATTERN } from "./envoy-native-records";

/** The bound of each text field of a token answer, in bytes. */
export const TOKEN_ANSWER_LIMITS = {
  scope: 64,
} as const;

/**
 * The authority of a session's token: the object that the broker writes into the token's answer and
 * into its introspection. Its context id hashes all of it but `approve_only`.
 *
 * Its text is one JSON object with no white space, with the members in the order below. One
 * authority has one text.
 */
export interface TokenAnswer {
  readonly scope: string;
  readonly read_only: boolean;
  readonly approve_only: boolean;
  /** The token's project keys, each once and in the order of their bytes. */
  readonly projects: readonly string[];
  /** The session's owner, absent where it has none. */
  readonly owner?: string;
  /** The session's binding generation, 0 where it has no binding. */
  readonly binding_generation: number;
}

export function readProjectKeys(r: RecordReader, max = Number.POSITIVE_INFINITY): string[] {
  const projects = r.array("projects");
  if (projects.length > max) r.fail(`projects holds more than ${max} keys`);
  const keys = projects.map((project) =>
    typeof project === "string" && PROJECT_KEY_PATTERN.test(project)
      ? project
      : r.fail("projects holds no project key")
  );
  if (keys.some((key, i) => i > 0 && (keys[i - 1] as string) >= key)) {
    r.fail("projects is not sorted and unique");
  }
  return keys;
}

export function readTokenAnswer(r: RecordReader): TokenAnswer {
  r.keys(["scope", "read_only", "approve_only", "projects", "binding_generation"], ["owner"]);
  return {
    scope: r.matching(
      "scope",
      (value) =>
        value.length <= TOKEN_ANSWER_LIMITS.scope && ENVOY_VISIBLE_ASCII_PATTERN.test(value),
      "a canonical scope"
    ),
    read_only: r.boolean("read_only"),
    approve_only: r.boolean("approve_only"),
    projects: readProjectKeys(r),
    ...(r.has("owner") ? { owner: r.matching("owner", isContextOwner, "a session's owner") } : {}),
    binding_generation: r.integer("binding_generation"),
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
  });
}

/** The text of `answer`, which `decodeTokenAnswer` takes back. Throws a TypeError for an answer that
 *  the decoder refuses, an unsorted project list among them. */
export function encodeTokenAnswer(answer: TokenAnswer): string {
  const text = writeTokenAnswer(answer);
  if (decodeTokenAnswer(text) === undefined) throw new TypeError(`not a token answer: ${text}`);
  return text;
}

/** The authority that `text` holds, or undefined for a missing, unknown or malformed member and for
 *  any text but the one that `encodeTokenAnswer` writes for what it holds. */
export function decodeTokenAnswer(text: string): TokenAnswer | undefined {
  let answer: TokenAnswer;
  try {
    answer = readTokenAnswer(RecordReader.parse("token answer", text));
  } catch {
    return undefined;
  }
  return writeTokenAnswer(answer) === text ? answer : undefined;
}

/** The part of `answer` that a context id binds. */
export function tokenAnswerAuthority(answer: TokenAnswer): EnvoyContextAuthority {
  return {
    scope: answer.scope,
    read_only: answer.read_only,
    projects: answer.projects,
    owner: answer.owner ?? "",
    binding_generation: answer.binding_generation,
  };
}

/** The id of the authorization context that `answer` gives session `sid`. `approve_only` is no input
 *  of it. */
export function tokenAnswerContextId(answer: TokenAnswer, sid: string): string {
  return contextId(sid, tokenAnswerAuthority(answer));
}
