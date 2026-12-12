import { PROJECT_KEY_PATTERN } from "./dispatch-tools-constants";
import { contextId } from "./envoy-native-context";
import { ENVOY_TRANSFER_LIMITS } from "./envoy-native-records";
import { readNativeJson } from "./envoy-native-text";

/**
 * The four fields of a session's token answer that Envoy's native library reads, and their codec:
 * the admission profile its host picks a transport by, and the canonical scope, `read_only` and
 * projects that the session's context id binds (`contextId`). The Go twin is `native.TokenAnswer`
 * in packages/envoy/listenerwire/native (tokenanswer.go), scripts/gen-go-envoy-native-token.ts
 * writes the bounds below into token_generated.go there, and fixtures/envoy-native/token-answer.json
 * is the vector set both run.
 *
 * The answer is one JSON object, fields in this order: `admission_profile` and
 * `admission_profile_version`, the profile's name and version, each visible ASCII as a transfer
 * key's target profile is; `scope`, the canonical scope, visible ASCII; `read_only`; and
 * `projects`, project keys each once and in bytewise order, empty for a token of no project. Its
 * strings are written as `JSON.stringify` writes them. The decoder reads the fields, writes them
 * again and takes the text only when it is what it wrote, so white space, another field order, a
 * field twice, an unknown field, an escape the writer does not write, an unsorted list and a
 * project named twice are each refused, and one answer has one text.
 */

/** The bound of each text field of a token answer, in bytes. */
export const TOKEN_ANSWER_LIMITS = {
  /** The admission profile is the profile a transfer key names as its target, so the two share
   *  their bounds. */
  admission_profile: ENVOY_TRANSFER_LIMITS.target_profile,
  admission_profile_version: ENVOY_TRANSFER_LIMITS.target_profile_version,
  /** A canonical scope is one word. The bound is the profile's own, beside it: the broker's
   *  project scopes (`ProjectScope*` in packages/envoy/internal/cipher/oauthwire) are 11 bytes at
   *  the longest. */
  scope: 64,
} as const;

export interface TokenAnswer {
  readonly admission_profile: string;
  readonly admission_profile_version: string;
  readonly scope: string;
  readonly read_only: boolean;
  /** The token's project keys, each once and in bytewise order. */
  readonly projects: readonly string[];
}

/** Visible ASCII alone: the rule of a transfer key's target profile and version. */
const VISIBLE_ASCII = /^[\x21-\x7e]+$/;

/** Whether `value` is visible ASCII of at most `max` bytes, which is its length in characters. */
function isVisibleText(value: unknown, max: number): value is string {
  return typeof value === "string" && value.length <= max && VISIBLE_ASCII.test(value);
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
 *  `JSON.stringify` writes in the order its keys were made. */
function writeTokenAnswer(answer: TokenAnswer): string {
  return JSON.stringify({
    admission_profile: answer.admission_profile,
    admission_profile_version: answer.admission_profile_version,
    scope: answer.scope,
    read_only: answer.read_only,
    projects: answer.projects,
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
 * list out of bytewise order or naming a project twice, or any text but the one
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
  const { read_only: readOnly, projects } = fields;
  if (
    !isVisibleText(profile, TOKEN_ANSWER_LIMITS.admission_profile) ||
    !isVisibleText(version, TOKEN_ANSWER_LIMITS.admission_profile_version) ||
    !isVisibleText(scope, TOKEN_ANSWER_LIMITS.scope) ||
    typeof readOnly !== "boolean" ||
    !isProjectList(projects)
  ) {
    return undefined;
  }
  const answer: TokenAnswer = {
    admission_profile: profile,
    admission_profile_version: version,
    scope,
    read_only: readOnly,
    projects,
  };
  return writeTokenAnswer(answer) === text ? answer : undefined;
}

/** The id of the authorization context `answer` gives session `sid`: `contextId` of its scope,
 *  `read_only` and projects. The Go twin is `native.TokenAnswer.ContextID`. */
export function tokenAnswerContextId(answer: TokenAnswer, sid: string): string {
  return contextId(sid, answer.scope, answer.read_only, answer.projects);
}
