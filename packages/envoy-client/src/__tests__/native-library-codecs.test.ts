import {
  afterAll,
  beforeAll,
  expect,
  mock,
  describe as serviceDescribe,
  test as serviceTest,
} from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import path from "node:path";
import * as contracts from "@legion/contracts";
import * as native from "@legion/contracts/envoy-native";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import { type Msg, type NatsConnection, headers as natsHeaders } from "@nats-io/nats-core";
import ts from "typescript";
import { catchupRigMissing } from "../../test/native/catchup-service";
import { CREATION_CODEC_CASE, CREATION_CODEC_RUN } from "../../test/native/codec-creation-case";
import {
  CODEC_SWAP_PRELOAD,
  ENVOY_NATIVE_CODEC_SWAP,
  type NamedCodecSwap,
} from "../../test/native/codec-swap-preload";
import { drivenClock } from "../../test/native/driven-clock";
import { CTX, SID } from "../../test/native/frame-builders";
import {
  otherDescribe as describe,
  takesServiceRows,
  otherTest as test,
} from "../../test/native/row-kinds";
import {
  CatchupClient,
  type CatchupClientVerb,
  type ContextChangeVerb,
} from "../native/catchup-client";
import { nativePeriods } from "../native/clock";
import { type ChangeRequest, ContextChange } from "../native/context-change";
import { readEnvelope } from "../native/envelope";
import { FrameAcceptance } from "../native/frame-acceptance";
import { cryptoRandomBytes, type RandomId128 } from "../native/ids";
import { ContextInbox } from "../native/inbox";
import { natsPositionStore } from "../native/positions";
import { presenceEntry } from "../native/presence";
import { inboxRoleServiceTransport } from "../native/receipts";
import { readRoleCatchup } from "../native/role-catchup";
import { spawnWatched } from "../process-group";

const NATIVE_VECTORS = path.join(import.meta.dir, "../../../contracts/fixtures/envoy-native");
const ROLE_CLAIM_VECTORS = path.join(
  import.meta.dir,
  "../../../contracts/fixtures/role-claim.json"
);
const CATCHUP_VECTORS = path.join(import.meta.dir, "../../../envoy/listenerwire/testdata/catchup");
const LIBRARY = path.join(import.meta.dir, "../native");

const REAL_NATIVE = { ...native };
const REAL_CONTRACTS = { ...contracts };
const NATIVE_EXPORTS: Readonly<Record<string, unknown>> = REAL_NATIVE;
const CONTRACTS_EXPORTS: Readonly<Record<string, unknown>> = REAL_CONTRACTS;

const UTF8 = new TextDecoder();
const BYTES = new TextEncoder();
const PERIODS = nativePeriods();
const REQUEST_ID = "c".repeat(32) as RandomId128;

type Row = Readonly<Record<string, unknown>>;
type Fn = (...args: unknown[]) => unknown;
type Headers = readonly (readonly [string, string])[];

/** A form of the shared vector files: a catch-up file by its type, or a section of a native file. */
interface Form {
  readonly name: string;
  readonly rows: readonly Row[];
}

/** The JSON object or array `value` holds as text, or undefined. */
function jsonContainer(value: unknown): unknown {
  if (typeof value !== "string" || !/^\s*[[{]/.test(value)) return undefined;
  try {
    return JSON.parse(value);
  } catch {
    return undefined;
  }
}

function isHeaderList(value: unknown): value is Headers {
  return (
    Array.isArray(value) &&
    value.every(
      (entry) => Array.isArray(entry) && entry.length === 2 && typeof entry[0] === "string"
    )
  );
}

/** Whether a row's member `key` holds a form's wire text: a JSON object or array as text, a
 *  header list, a header's value or a body. */
function holdsWire(key: string, value: unknown): boolean {
  if (key === "headers") return isHeaderList(value);
  return (
    typeof value === "string" &&
    (key === "value" || key === "body" || jsonContainer(value) !== undefined)
  );
}

function sharedForms(): Form[] {
  const forms: Form[] = [];
  for (const file of readdirSync(CATCHUP_VECTORS).sort()) {
    const vectors = JSON.parse(readFileSync(path.join(CATCHUP_VECTORS, file), "utf8")) as {
      readonly type: string;
      readonly valid?: readonly Row[];
      readonly rows?: readonly Row[];
    };
    forms.push({ name: vectors.type, rows: vectors.valid ?? vectors.rows ?? [] });
  }
  for (const file of readdirSync(NATIVE_VECTORS).sort()) {
    const sections = JSON.parse(readFileSync(path.join(NATIVE_VECTORS, file), "utf8")) as Record<
      string,
      unknown
    > & {
      readonly types?: Readonly<Record<string, { readonly valid: readonly Row[] }>>;
    };
    for (const [type, vectors] of Object.entries(sections.types ?? {})) {
      forms.push({ name: `${file}#${type}`, rows: vectors.valid });
    }
    for (const [section, rows] of Object.entries(sections)) {
      if (/^(refused|invalid)$|_(refused|refusals)$/.test(section) || !Array.isArray(rows))
        continue;
      const first: unknown = rows[0];
      if (first === null || typeof first !== "object" || Array.isArray(first)) continue;
      const fields = Object.entries(first);
      const wire = fields.filter(([key, value]) => holdsWire(key, value)).map(([key]) => key);
      const read = fields.filter(([key]) => key !== "name" && !wire.includes(key));
      if (wire.length > 0 && read.length > 0) forms.push({ name: `${file}#${section}`, rows });
    }
  }
  const claims = JSON.parse(readFileSync(ROLE_CLAIM_VECTORS, "utf8")) as Record<string, Row[]>;
  for (const [section, rows] of Object.entries(claims)) {
    forms.push({
      name: `role-claim.json#${section}`,
      rows: rows.filter((row) => row.refused !== true),
    });
  }
  return forms;
}

/** A contracts export that writes or reads a form: by its name, or the generic catch-up codec
 *  (`encodeCatchup`, `decodeCatchup`) of one type. */
type Codec = string | { readonly catchup: string };

const codecName = (codec: Codec): string =>
  typeof codec === "string"
    ? codec
    : `encodeCatchup/decodeCatchup(${JSON.stringify(codec.catchup)})`;

/**
 * The codecs of each form that is not a catch-up wire type alone, whose codec is the generic one
 * of its type. A form's codecs write or read its wire text; a digest, a key, a bound or a decision
 * over a decoded value (`headerBlockBytes`, `fanoutMarkerId`, `acceptFrameMailbox`,
 * `tokenAnswerContextId`) is none.
 */
const CODECS: Readonly<Record<string, readonly Codec[]>> = {
  CatchupAuthorityChain: ["decodeCatchupChained"],
  CatchupAuthorityParts: ["encodeCatchupAuthorityParts", "decodeCatchupAuthorityParts"],
  CatchupFollowerIndex: ["encodeCatchupFollowerIndex", "decodeCatchupFollowerIndex"],
  CatchupPatternIndex: ["encodeCatchupPatternIndex", "decodeCatchupPatternIndex"],
  CatchupRecoveryRecord: [{ catchup: "CatchupRecoveryRecord" }, "decodeCatchupRecoveryRecord"],
  CatchupTopicText: ["encodeCatchupTopicText", "decodeCatchupTopicText"],
  RecoveryBoundaries: [
    { catchup: "CatchupRecoveryRecord" },
    { catchup: "CatchupBucketRecoveryRecord" },
  ],
  RecoveryChain: ["decodeCatchupRecoveryRecord"],
  "budgets.json#header_blocks": ["encodeHeaderBlock"],
  "budgets.json#pages": ["encodeStoredReadPage", "decodeStoredReadPage"],
  "context-records.json#commit_answers": [
    "encodeEnvoyContextCommitAnswer",
    "decodeEnvoyContextCommitAnswer",
  ],
  "context-records.json#part_requests": [
    "encodeEnvoyContextPartRequest",
    "decodeEnvoyContextPartRequest",
  ],
  "context-records.json#manifests": ["encodeEnvoyContextManifest", "decodeEnvoyContextManifest"],
  "context-records.json#part_answers": [
    "encodeEnvoyContextPartAnswer",
    "decodeEnvoyContextPartAnswer",
  ],
  "context-records.json#refusals": ["encodeEnvoyContextRefusal", "decodeEnvoyContextRefusal"],
  "context-records.json#bindings": ["encodeEnvoyContextBinding", "decodeEnvoyContextBinding"],
  "context-records.json#challenges": ["encodeEnvoyContextChallenge", "decodeEnvoyContextChallenge"],
  "context-records.json#challenge_record_keys": [
    "encodeEnvoyContextBinding",
    "decodeEnvoyContextBinding",
  ],
  "context-records.json#watermarks": ["encodeEnvoyContextWatermark", "decodeEnvoyContextWatermark"],
  "context-records.json#retirement_pairs": [
    "encodeEnvoyContextRetirementPair",
    "decodeEnvoyContextRetirementPair",
  ],
  "context.json#vectors": ["contextText"],
  "dead-letter.json#records": ["encodeDeadLetter", "decodeDeadLetter"],
  "digest.json#publication_digest_headers": ["decodePublicationDigestHeader"],
  "digest.json#copy_headers": ["buildFanoutCopyHeader", "buildRoleCopyHeader"],
  "digest.json#session_contexts_values": ["sessionContextsHeaderValue"],
  "digest.json#session_contexts_headers": ["parseSessionContextsHeader"],
  "envelope.json#formats": ["decodeEnvelope"],
  "envelope.json#senders": ["statedSender"],
  "frames.json#builds": ["buildServiceFrame"],
  "frames.json#decodes": ["decodeFrame"],
  "frames.json#gap_marker_headers": ["isGapContextHeader", "isGapLossHeader"],
  "frames.json#gap_marker_decodes": ["decodeFrame"],
  "frames.json#fanout_markers": ["buildFanoutMarkerHeader", "decodeFrame"],
  "frames.json#withheld_gap_builds": ["buildServiceFrame"],
  "frames.json#withheld_gap_decodes": ["decodeFrame"],
  "frames.json#retention_gap_item_builds": ["buildServiceFrame"],
  "frames.json#mailbox_predecessors": ["formatMailboxPredecessor", "parseMailboxPredecessor"],
  "inherited-read.json#progress_reports": ["encodeProgressReport", "decodeProgressReport"],
  "inherited-read.json#requests": ["encodeInheritedReadRequest", "decodeInheritedReadRequest"],
  "inherited-read.json#answers": ["encodeInheritedReadAnswer", "decodeInheritedReadAnswer"],
  "inherited-read.json#frames": ["buildServiceFrame", "decodeFrame"],
  "inherited-read.json#acceptance": ["decodeFrame"],
  "marks.json#MarkSource": ["encodeMarkSource", "decodeMarkSource"],
  "marks.json#MarkRecord": ["encodeMarkRecord", "decodeMarkRecord"],
  "marks.json#MarkCopy": ["encodeMarkCopy", "decodeMarkCopy"],
  "marks.json#MarkEnd": ["encodeMarkEnd", "decodeMarkEnd"],
  "marks.json#EndAnswered": ["encodeEndAnswered", "decodeEndAnswered"],
  "marks.json#LaneMessage": ["encodeLaneMessage", "decodeLaneMessage"],
  "marks.json#MarkHeld": ["encodeMarkHeld", "decodeMarkHeld"],
  "marks.json#Held": ["encodeHeld", "decodeHeld"],
  "marks.json#IdentityRecord": ["encodeIdentityRecord", "decodeIdentityRecord"],
  "marks.json#FanoutIdentityRecord": ["encodeFanoutIdentityRecord", "decodeFanoutIdentityRecord"],
  "marks.json#MarksReconciled": ["encodeMarksReconciled", "decodeMarksReconciled"],
  "marks.json#ReconcileGen": ["encodeReconcileGen", "decodeReconcileGen"],
  "marks.json#FanoutFence": ["encodeFanoutFence", "decodeFanoutFence"],
  "marks.json#WakeKeyValue": ["encodeWakeKeyValue", "decodeWakeKeyValue"],
  "marks.json#MarksRepairPartition": ["encodeMarksRepairPartition", "decodeMarksRepairPartition"],
  "marks.json#MarksRepair": ["encodeMarksRepair", "decodeMarksRepair"],
  "marks.json#MoveBackRequest": ["encodeMoveBackRequest", "decodeMoveBackRequest"],
  "marks.json#MoveBackReply": ["encodeMoveBackReply", "decodeMoveBackReply"],
  "position.json#legacy": ["decodeEnvoyLegacyPosition"],
  "position.json#native": ["encodeEnvoyNativePosition", "decodeEnvoyNativePosition"],
  "presence.json#valid": ["encodeEnvoyPresence", "decodeEnvoyPresence"],
  "receipts.json#answers": ["encodeRoleReceiptAnswer", "decodeRoleReceiptAnswer"],
  "role-catchup.json#requests": ["encodeRoleCatchupRequest", "decodeRoleCatchupRequest"],
  "role-catchup.json#frames": ["buildServiceFrame", "decodeFrame"],
  "role-catchup.json#answers": ["encodeRoleCatchupAnswer", "decodeRoleCatchupAnswer"],
  "role-chain.json#requests": ["encodeRoleChainRequest", "decodeRoleChainRequest"],
  "role-chain.json#answers": ["encodeRoleChainAnswer", "decodeRoleChainAnswer"],
  "role-chain.json#decode_only": ["decodeRoleChainAnswer"],
  "role-claim.json#requests": ["decodeRoleClaimRequest"],
  "role-claim.json#answers": ["decodeRoleClaimAnswer"],
  "role-lease-read.json#requests": ["encodeRoleLeaseReadRequest", "decodeRoleLeaseReadRequest"],
  "role-lease-read.json#reads": ["encodeRoleLeaseRead", "decodeRoleLeaseRead"],
  "role-receipt-request.json#requests": ["encodeRoleReceiptRequest", "decodeRoleReceiptRequest"],
  "token-answer.json#answers": ["encodeTokenAnswer", "decodeTokenAnswer"],
  "transfer.json#valid": ["encodeEnvoyTransfer", "decodeEnvoyTransfer"],
};

function codecsOf(form: Form): readonly Codec[] | undefined {
  return (
    CODECS[form.name] ??
    ((REAL_NATIVE.CATCHUP_WIRE_TYPES as readonly string[]).includes(form.name)
      ? [{ catchup: form.name }]
      : undefined)
  );
}

/** What a file of src/native/ holds, read from its syntax tree with comments left out. */
interface LibraryFile {
  readonly name: string;
  /** The values it imports from @legion/contracts and its subpaths. */
  readonly imports: ReadonlySet<string>;
  /** Every string literal, in types too. */
  readonly literals: ReadonlySet<string>;
  /** Each place it reads or writes JSON or bytes itself, as `<file> <function> <call>`. */
  readonly sites: readonly string[];
  /** Each string that writes a JSON member or names a header of the shared vectors' frames. */
  readonly wireStrings: readonly string[];
}

function ownerOf(node: ts.Node, source: ts.SourceFile): string {
  const names: string[] = [];
  for (let at = node.parent; at !== undefined; at = at.parent) {
    if (
      (ts.isFunctionDeclaration(at) || ts.isMethodDeclaration(at) || ts.isClassDeclaration(at)) &&
      at.name !== undefined
    ) {
      names.unshift(at.name.getText(source));
    } else if (ts.isConstructorDeclaration(at)) {
      names.unshift("constructor");
    } else if (
      ts.isVariableDeclaration(at) &&
      ts.isIdentifier(at.name) &&
      at.initializer !== undefined &&
      (ts.isArrowFunction(at.initializer) || ts.isFunctionExpression(at.initializer))
    ) {
      names.unshift(at.name.text);
    }
  }
  return names.join(".") || "<module>";
}

function readLibrary(headerNames: ReadonlySet<string>): LibraryFile[] {
  return readdirSync(LIBRARY)
    .filter((name) => name.endsWith(".ts"))
    .sort()
    .map((name) => {
      const source = ts.createSourceFile(
        name,
        readFileSync(path.join(LIBRARY, name), "utf8"),
        ts.ScriptTarget.Latest,
        true
      );
      const imports = new Set<string>();
      const literals = new Set<string>();
      const sites: string[] = [];
      const wireStrings: string[] = [];
      const visit = (node: ts.Node): void => {
        if (
          ts.isImportDeclaration(node) &&
          ts.isStringLiteral(node.moduleSpecifier) &&
          /^@legion\/contracts(\/|$)/.test(node.moduleSpecifier.text) &&
          node.importClause !== undefined &&
          !node.importClause.isTypeOnly &&
          node.importClause.namedBindings !== undefined &&
          ts.isNamedImports(node.importClause.namedBindings)
        ) {
          for (const element of node.importClause.namedBindings.elements) {
            if (!element.isTypeOnly) imports.add((element.propertyName ?? element.name).text);
          }
        }
        if (ts.isImportDeclaration(node) && ts.isStringLiteral(node.moduleSpecifier)) {
          if (node.moduleSpecifier.text === "zod") sites.push(`${name} import zod`);
        }
        if (
          ts.isPropertyAccessExpression(node) &&
          ts.isIdentifier(node.expression) &&
          node.expression.text === "JSON"
        ) {
          sites.push(`${name} ${ownerOf(node, source)} JSON.${node.name.text}`);
        }
        if (
          ts.isNewExpression(node) &&
          ts.isIdentifier(node.expression) &&
          ["DataView", "TextDecoder", "TextEncoder"].includes(node.expression.text)
        ) {
          sites.push(`${name} ${ownerOf(node, source)} new ${node.expression.text}`);
        }
        if (
          ts.isStringLiteral(node) ||
          ts.isNoSubstitutionTemplateLiteral(node) ||
          ts.isTemplateHead(node) ||
          ts.isTemplateMiddle(node) ||
          ts.isTemplateTail(node)
        ) {
          literals.add(node.text);
          if (/"[^"]*"\s*:|\{"/.test(node.text) || headerNames.has(node.text)) {
            wireStrings.push(`${name}: ${JSON.stringify(node.text)}`);
          }
        }
        ts.forEachChild(node, visit);
      };
      visit(source);
      return { name, imports, literals, sites, wireStrings };
    });
}

/**
 * Each file of src/native/ that imports `codec`. The generic catch-up codec takes the type as a
 * value, so it reaches a type only where the file that imports it names the type, or imports
 * CATCHUP_VERB_TYPES and names a verb whose request or answer the type is.
 */
function importersOf(codec: Codec, files: readonly LibraryFile[]): string[] {
  if (typeof codec === "string") {
    return files.filter((file) => file.imports.has(codec)).map((file) => file.name);
  }
  const verbs = Object.entries(REAL_NATIVE.CATCHUP_VERB_TYPES)
    .filter(([, types]) => (types as readonly string[]).includes(codec.catchup))
    .map(([verb]) => verb);
  return files
    .filter(
      (file) =>
        (file.imports.has("encodeCatchup") || file.imports.has("decodeCatchup")) &&
        (file.literals.has(codec.catchup) ||
          (file.imports.has("CATCHUP_VERB_TYPES") && verbs.some((verb) => file.literals.has(verb))))
    )
    .map((file) => file.name);
}

/**
 * How a swap writes and reads a form otherwise. A form with named members (a JSON object, a header
 * block) is written with one member under another name and read with that member taken only from
 * that name, since every decoder takes members in any order; a form with none (bytes, a JSON
 * array, a text) is written and read in reverse.
 */
interface Mutation {
  readonly what: string;
  write(value: unknown): unknown;
  read(value: unknown): unknown;
}

function renamedMembers(
  value: unknown,
  rename: (members: { name: string; value: string }[]) => { name: string; value: string }[]
): unknown {
  const text =
    typeof value === "string"
      ? value
      : value instanceof Uint8Array
        ? UTF8.decode(value)
        : undefined;
  if (text === undefined) return value;
  let members: { name: string; value: string }[];
  try {
    members = REAL_NATIVE.jsonMembers(text);
  } catch {
    return value;
  }
  const renamed = `{${rename(members)
    .map((member) => `${JSON.stringify(member.name)}:${member.value}`)
    .join(",")}}`;
  return typeof value === "string" ? renamed : BYTES.encode(renamed);
}

function memberMutation(member: string): Mutation {
  const other = `swapped_${member}`;
  return {
    what: `writes member ${member} as ${other} and reads it only from there`,
    write: (value) =>
      renamedMembers(value, (members) =>
        members.map((entry) => (entry.name === member ? { ...entry, name: other } : entry))
      ),
    read: (value) =>
      renamedMembers(value, (members) =>
        members
          .filter((entry) => entry.name !== member)
          .map((entry) => (entry.name === other ? { ...entry, name: member } : entry))
      ),
  };
}

function headerMutation(header: string): Mutation {
  const other = `Swapped-${header}`;
  return {
    what: `writes header ${header} as ${other} and reads it only from there`,
    write: (value) =>
      isHeaderList(value)
        ? value.map(([name, text]) => [name === header ? other : name, text])
        : value,
    read: (value) =>
      isHeaderList(value)
        ? value
            .filter(([name]) => name !== header)
            .map(([name, text]) => [name === other ? header : name, text])
        : value,
  };
}

function reversed(value: unknown): unknown {
  if (typeof value === "string") return [...value].reverse().join("");
  if (value instanceof Uint8Array) return value.slice().reverse();
  if (Array.isArray(value) && value.every((part) => part instanceof Uint8Array)) {
    return value.map(reversed);
  }
  return value;
}

const REVERSAL: Mutation = {
  what: "writes and reads it in reverse",
  write: reversed,
  read: reversed,
};

/** The wire text of a vector: its first JSON object text, else its header block. */
function wireOf(row: Row): unknown {
  for (const value of Object.values(row)) {
    const parsed = jsonContainer(value);
    if (parsed !== undefined && !Array.isArray(parsed)) return value;
  }
  return isHeaderList(row.headers) ? row.headers : undefined;
}

/** The mutation of a form whose vectors hold the wire texts `wires`: one member every vector
 *  holds, or the reversal where they hold no named member. */
function mutationOf(wires: readonly unknown[]): Mutation {
  if (wires.length > 0 && wires.every((wire): wire is string => typeof wire === "string")) {
    const named = wires.map((wire) => REAL_NATIVE.jsonMembers(wire).map((member) => member.name));
    const member = named[0]?.find((name) => named.every((names) => names.includes(name)));
    if (member === undefined) throw new Error("no member is common to every vector of the form");
    return memberMutation(member);
  }
  if (wires.length > 0 && wires.every(isHeaderList)) {
    // The frame machine shows only whether it took a message as a frame, so the header moved is
    // one without which the contracts read no vector's frame.
    const header = wires[0]
      ?.map(([name]) => name)
      .find((name) =>
        wires.every(
          (wire) =>
            wire.some(([held]) => held === name) &&
            !REAL_NATIVE.decodeFrame(
              wire.filter(([held]) => held !== name) as native.NativeHeaders,
              new Uint8Array()
            ).ok
        )
      );
    if (header === undefined) throw new Error("no header every frame of the form needs");
    return headerMutation(header);
  }
  return REVERSAL;
}

/** The export of either module the library imports from, by name. */
function realExport(name: string): Fn {
  const found = NATIVE_EXPORTS[name] ?? CONTRACTS_EXPORTS[name];
  if (typeof found !== "function") throw new Error(`the contracts export no function ${name}`);
  return found as Fn;
}

/** The mutants that stand for `codecs` under `mutation`, by export name. */
function mutants(codecs: readonly Codec[], mutation: Mutation): Map<string, Fn> {
  const out = new Map<string, Fn>();
  for (const codec of codecs) {
    if (typeof codec !== "string") {
      const encode = realExport("encodeCatchup");
      const decode = realExport("decodeCatchup");
      out.set("encodeCatchup", (type, value) =>
        type === codec.catchup ? mutation.write(encode(type, value)) : encode(type, value)
      );
      out.set("decodeCatchup", (type, body) =>
        decode(type, type === codec.catchup ? mutation.read(body) : body)
      );
      continue;
    }
    const real = realExport(codec);
    if (/^(encode|build)/.test(codec)) {
      out.set(codec, (...args) => mutation.write(real(...args)));
      continue;
    }
    const wireAt = codec === "decodeCatchupAuthorityParts" ? 2 : 0;
    out.set(codec, (...args) =>
      real(...args.map((arg, at) => (at === wireAt ? mutation.read(arg) : arg)))
    );
  }
  return out;
}

/** The mutants in place while a row runs under the swap. */
let swapped: ReadonlyMap<string, Fn> | undefined;

/** One vector a case runs its library path on. `got` builds the path afresh at each call. */
interface VectorRun {
  readonly name: string;
  readonly got: () => unknown;
  /** What the vector says the path gives, from what the path gave where the vector is the
   *  contracts' own reading of it. */
  readonly want: (got: unknown) => unknown;
}

/** The library's own path of one form, run against the form's vectors. */
interface FormCase {
  readonly path: string;
  /** The vectors of the form the path takes; every one when absent. */
  readonly takes?: (row: Row) => boolean;
  /** The wire text of a vector the mutation is chosen from, when it is not `wireOf`'s. */
  readonly wire?: (row: Row) => unknown;
  readonly runs: (rows: readonly Row[]) => readonly VectorRun[];
}

async function outcome(run: () => unknown): Promise<unknown> {
  try {
    return await run();
  } catch (error) {
    return { threw: (error as Error).message };
  }
}

/** A context inbox on a connection that sends nothing: it keeps what the library publishes, and a
 *  row answers the last request on its reply subject. */
function stubInbox() {
  const published: {
    readonly subject: string;
    readonly payload: Uint8Array;
    readonly reply: string;
  }[] = [];
  let deliver: ((error: null, message: Msg) => void) | undefined;
  let closeAtPublish = false;
  const clock = drivenClock();
  const connection = {
    subscribe(_subject: string, options: { callback: (error: null, message: Msg) => void }) {
      deliver = options.callback;
      return { unsubscribe() {} };
    },
    publish(subject: string, payload: string | Uint8Array, options?: { readonly reply?: string }) {
      published.push({
        subject,
        payload: typeof payload === "string" ? BYTES.encode(payload) : payload,
        reply: options?.reply ?? "",
      });
      if (closeAtPublish) inbox.close();
    },
  } as unknown as NatsConnection;
  const inbox = new ContextInbox({
    connection,
    session: SID,
    context: CTX,
    clock,
    random: cryptoRandomBytes,
  });
  return {
    inbox,
    published,
    client: new CatchupClient({
      inbox,
      session: SID,
      context: CTX,
      periods: PERIODS,
      random: cryptoRandomBytes,
    }),
    /**
     * Ends a change once it acted on the answer it was given: a request it sends next is closed as
     * it goes, and the request the answer was for, if it dropped the answer, is lost. A change
     * sends its next request only after its answer's promise settles, so the inbox cannot close
     * before it.
     */
    endChange(): void {
      closeAtPublish = true;
      clock.advance(PERIODS.catchupAnswerWaitMs);
    },
    answer(data: string | Uint8Array, headers = natsHeaders()): void {
      const reply = published.at(-1)?.reply;
      if (reply === undefined || deliver === undefined) throw new Error("no request to answer");
      deliver(null, {
        subject: reply,
        data: typeof data === "string" ? BYTES.encode(data) : data,
        headers,
      } as unknown as Msg);
    },
    /** The first payload published, as text. */
    sent(): string {
      const first = published[0];
      if (first === undefined) throw new Error("nothing was published");
      return UTF8.decode(first.payload);
    },
  };
}

const FORMS = sharedForms();

function form(name: string): Form {
  const found = FORMS.find((candidate) => candidate.name === name);
  if (found === undefined) throw new Error(`the shared vector files hold no form ${name}`);
  return found;
}

const withoutRequestId = (value: object): Record<string, unknown> =>
  Object.fromEntries(Object.entries(value).filter(([key]) => key !== "request_id"));

/** A verb's request as CatchupClient.send writes it. */
function sentRequest(verb: CatchupClientVerb): FormCase {
  const [type] = REAL_NATIVE.CATCHUP_VERB_TYPES[verb];
  return {
    path: `CatchupClient.send("${verb}")`,
    runs: (rows) =>
      rows.map((row) => {
        const value = REAL_NATIVE.decodeCatchup(type, row.value as string) as {
          request_id: string;
        };
        return {
          name: row.name as string,
          want: () => row.encoded ?? row.value,
          got: async () => {
            const wire = stubInbox();
            const pending = wire.client.send(
              verb,
              value.request_id as RandomId128,
              withoutRequestId(value) as never
            );
            wire.inbox.close();
            await pending;
            return wire.sent();
          },
        };
      }),
  };
}

/** A verb's answer as CatchupClient.send reads it, to a request of the verb's first vector. */
function readAnswer(verb: CatchupClientVerb): FormCase {
  const [requestType, answerType] = REAL_NATIVE.CATCHUP_VERB_TYPES[verb];
  return {
    path: `CatchupClient.send("${verb}")`,
    runs: (rows) => {
      const [first] = form(requestType).rows;
      const request = withoutRequestId(
        REAL_NATIVE.decodeCatchup(requestType, first?.value as string)
      );
      return rows.map((row) => {
        // Each answer type of a verb answered in catch-up's envelope names its request.
        const answer = REAL_NATIVE.decodeCatchup(answerType, row.value as string) as {
          readonly request_id: string;
        };
        return {
          name: row.name as string,
          want: () => ({ type: "answer", value: withoutRequestId(answer) }),
          got: async () => {
            const wire = stubInbox();
            const pending = wire.client.send(
              verb,
              answer.request_id as RandomId128,
              request as never
            );
            wire.answer(row.value as string);
            wire.inbox.close();
            return pending;
          },
        };
      });
    },
  };
}

/** A change's request as CatchupClient.change sends it whole. */
function changeRequest(verb: ContextChangeVerb): FormCase {
  const [type] = REAL_NATIVE.CATCHUP_VERB_TYPES[verb];
  return {
    path: `CatchupClient.change(stageChange("${verb}"))`,
    runs: (rows) =>
      rows.map((row) => {
        const value = REAL_NATIVE.decodeCatchup(type, row.value as string) as {
          request_id: string;
        };
        return {
          name: row.name as string,
          want: () => row.encoded ?? row.value,
          got: async () => {
            const wire = stubInbox();
            const staged = wire.client.stageChange(verb, withoutRequestId(value) as never);
            const pending = wire.client.change(staged, value.request_id as RandomId128);
            wire.inbox.close();
            await pending;
            return wire.sent();
          },
        };
      }),
  };
}

/** A change's bare answer as CatchupClient.change reads it: the request it was sent for, how many
 *  requests went out once it came, and what became of the change. */
function changeAnswer(
  verb: ContextChangeVerb,
  read: (text: string) => { readonly change: string; readonly want: unknown },
  body: (change: string) => Record<string, unknown>
): FormCase {
  return {
    path: `CatchupClient.change(stageChange("${verb}"))`,
    runs: (rows) =>
      rows.map((row) => {
        const { change, want } = read(row.value as string);
        return {
          name: row.name as string,
          want: () => want,
          got: async () => {
            const wire = stubInbox();
            const staged = wire.client.stageChange(verb, body(change) as never);
            const pending = wire.client.change(staged, REQUEST_ID);
            wire.answer(row.value as string);
            wire.endChange();
            const ended = await pending;
            return { sent: wire.published.length, outcome: ended };
          },
        };
      }),
  };
}

const firstRegistration = (change: string): Record<string, unknown> => ({
  ...withoutRequestId(
    REAL_NATIVE.decodeCatchup(
      "CatchupRegisterRequest",
      form("CatchupRegisterRequest").rows[0]?.value as string
    )
  ),
  change,
});

/** Topics enough to carry a registration past ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES. */
const PAST_THE_BOUND = Array.from(
  { length: 200 },
  (_, at) => `notifications.team.${"p".repeat(3000)}${at}`
);

/** The requests ContextChange writes for a registration past the part request bound: its part
 *  requests, then its manifest. */
function stagedParts(session: string, body: Record<string, unknown>): ChangeRequest[] {
  const staged = new ContextChange(session, "register", body as never);
  const requests: ChangeRequest[] = [];
  for (;;) {
    const request = staged.request(REQUEST_ID);
    requests.push(request);
    if (request.items === 0) return requests;
    staged.stored();
  }
}

const hex = (bytes: Uint8Array): string => Buffer.from(bytes).toString("hex");

/** The items of `kind` the part requests of `requests` carry, in order, read by the contracts. */
function stagedItems(requests: readonly ChangeRequest[], kind: string): string[] {
  return requests
    .filter((request) => request.items > 0)
    .flatMap((request) => REAL_NATIVE.decodeEnvoyContextPartRequest(request.body).items)
    .filter((item) => item.kind === kind)
    .map((item) => hex(item.bytes));
}

/** What the contracts write again of what they read in `text`, or their refusal of it. */
function rewritten<T>(
  decode: (text: never) => T,
  encode: (value: T) => unknown,
  text: unknown
): unknown {
  try {
    return encode(decode(text as never));
  } catch (error) {
    return { refused: (error as Error).message };
  }
}

/** The frame refusals the frame machine drops a message for. */
const REFUSAL_DROPS: readonly string[] = [...REAL_NATIVE.FRAME_REFUSAL_REASONS, "wrong_stream"];

/** A frame vector's header block: a fanout marker's frame is its stored header block with the
 *  headers its republish adds after it. */
const frameHeaders = (row: Row): native.NativeHeaders => [
  ...(row.headers as native.NativeHeaders),
  ...((row.republish as native.NativeHeaders | undefined) ?? []),
];

/** A frame vector as FrameAcceptance takes it: on the live subject of the session whose mailbox it
 *  names, or of a session that holds every role, with the refusal it drops the message for. */
const frameRead: FormCase = {
  path: "FrameAcceptance.receive",
  takes: (row) => row.frame !== null && row.refused === undefined,
  wire: frameHeaders,
  runs: (rows) =>
    rows.map((row) => ({
      name: row.name as string,
      want: () => "taken",
      got: () => {
        const headers = frameHeaders(row);
        const mailbox =
          headers.find(([name]) => name === REAL_NATIVE.NATS_SUBJECT_HEADER)?.[1] ?? "";
        const own = REAL_NATIVE.parseSessionMailboxSubject(mailbox) ?? { sid: SID, ctx: CTX };
        const machine = new FrameAcceptance({
          session: own.sid,
          context: own.ctx,
          bound: { frames: 16, bytes: 1 << 24 },
          heldRole: () => true,
        });
        const decisions = machine.receive({
          subject: REAL_NATIVE.sessionLiveSubject(own.sid, own.ctx),
          headers,
          payload: BYTES.encode((row.body as string | undefined) ?? ""),
        });
        return (
          decisions.find(
            (decision) => decision.type === "drop" && REFUSAL_DROPS.includes(decision.reason)
          ) ?? "taken"
        );
      },
    })),
};

/** A vector the contracts decode: a row of refused vectors in the same section names no value. */
const tookDecoded = (row: Row): boolean => typeof row.decoded === "object" && row.decoded !== null;

/** The library's path of each form it reaches, by form. */
const CASES: Readonly<Record<string, FormCase>> = {
  CatchupTailRequest: sentRequest("tail"),
  CatchupTailAnswer: readAnswer("tail"),
  CatchupCatchupRequest: sentRequest("catchup"),
  CatchupCatchupAnswer: readAnswer("catchup"),
  CatchupInheritedRequest: sentRequest("inherited"),
  CatchupInheritedAnswer: readAnswer("inherited"),
  CatchupDeadLetterRequest: sentRequest("deadletter"),
  CatchupDeadLetterAnswer: readAnswer("deadletter"),
  CatchupChargeRequest: sentRequest("charge"),
  CatchupChargeAnswer: readAnswer("charge"),
  CatchupRegisterRequest: changeRequest("register"),
  CatchupFollowRequest: changeRequest("follow"),
  CatchupUnfollowRequest: changeRequest("unfollow"),
  CatchupRetireRequest: changeRequest("retire"),
  CatchupRegisterResult: changeAnswer(
    "register",
    (text) => {
      const result = REAL_NATIVE.decodeCatchup("CatchupRegisterResult", text);
      const change = result.commit.change;
      return { change, want: { sent: 1, outcome: { type: "answer", value: { result } } } };
    },
    firstRegistration
  ),
  "context-records.json#commit_answers": changeAnswer(
    "retire",
    (text) => {
      const result = REAL_NATIVE.decodeEnvoyContextCommitAnswer(text);
      return {
        change: result.change,
        want: { sent: 1, outcome: { type: "answer", value: { result } } },
      };
    },
    (change) => ({ change })
  ),
  // A refusal that names a text or part the service lacks sends the change again rather than
  // ending it, so the inbox's close ends the second request.
  "context-records.json#refusals": changeAnswer(
    "retire",
    (text) => {
      const refusal = REAL_NATIVE.decodeEnvoyContextRefusal(text);
      return {
        change: refusal.change,
        want: ["text_missing", "authority_missing"].includes(refusal.refused)
          ? { sent: 2, outcome: { type: "closed" } }
          : { sent: 1, outcome: { type: "answer", value: { refusal } } },
      };
    },
    (change) => ({ change })
  ),
  "context-records.json#challenges": changeAnswer(
    "register",
    (text) => {
      const challenge = REAL_NATIVE.decodeEnvoyContextChallenge(text);
      return {
        change: challenge.change,
        want: { sent: 1, outcome: { type: "answer", value: { challenge } } },
      };
    },
    firstRegistration
  ),
  // The library writes a topic text, an authority part, a part request and a manifest only for a
  // change past ENVOY_CONTEXT_PART_REQUEST_MAX_BYTES, so each runs a registration that long.
  CatchupTopicText: {
    path: "ContextChange.request, a registration in parts",
    runs: (rows) =>
      rows.map((row, at) => ({
        name: row.name as string,
        want: () => Buffer.from(row.bytes as string, "base64").toString("hex"),
        got: () =>
          stagedItems(
            stagedParts(SID, {
              ...firstRegistration(REQUEST_ID),
              topics: [...rows.map((each) => each.topic), ...PAST_THE_BOUND],
            }),
            "topic_text"
          )[at],
      })),
  },
  CatchupAuthorityParts: {
    path: "ContextChange.request, a registration in parts",
    runs: (rows) =>
      rows.map((row) => ({
        name: row.name as string,
        want: () =>
          (row.parts as string[]).map((part) => Buffer.from(part, "base64").toString("hex")),
        got: () =>
          stagedItems(
            stagedParts(row.sid as string, {
              ...firstRegistration(REQUEST_ID),
              scope: row.scope,
              read_only: row.read_only,
              projects: row.projects,
              topics: PAST_THE_BOUND,
            }),
            "staged_authority_part"
          ),
      })),
  },
  // No part request a vector holds is one the library writes, since none is near the bound: each
  // request the library writes is held to the contracts' own writing of what it reads in it.
  "context-records.json#part_requests": {
    path: "ContextChange.request, a registration in parts",
    runs: () => [
      {
        name: "the part requests of a registration past the bound",
        got: () =>
          stagedParts(SID, { ...firstRegistration(REQUEST_ID), topics: PAST_THE_BOUND })
            .filter((request) => request.items > 0)
            .map((request) => hex(request.body)),
        want: (got) =>
          (got as string[]).map((body) =>
            rewritten(
              REAL_NATIVE.decodeEnvoyContextPartRequest,
              (request) => hex(REAL_NATIVE.encodeEnvoyContextPartRequest(request)),
              Buffer.from(body, "hex")
            )
          ),
      },
    ],
  },
  "context-records.json#manifests": {
    path: "ContextChange.request, a registration in parts",
    runs: () => [
      {
        name: "the manifest of a registration past the bound",
        got: () => {
          const requests = stagedParts(SID, {
            ...firstRegistration(REQUEST_ID),
            topics: PAST_THE_BOUND,
          });
          return UTF8.decode(requests.at(-1)?.body);
        },
        want: (got) =>
          rewritten(
            REAL_NATIVE.decodeEnvoyContextManifest,
            REAL_NATIVE.encodeEnvoyContextManifest,
            got
          ),
      },
    ],
  },
  // A part answer is taken for the part request that stored as many items, so each vector's
  // registration puts that many items in its first part request: its topics, then the first of
  // its authority's parts, which with one more would pass the bound. A part answer that stores no
  // item answers no part request.
  "context-records.json#part_answers": {
    path: 'CatchupClient.change(stageChange("register")), in parts',
    takes: (row) => REAL_NATIVE.decodeEnvoyContextPartAnswer(row.value as string).stored > 0,
    runs: (rows) =>
      rows.map((row) => {
        const answer = REAL_NATIVE.decodeEnvoyContextPartAnswer(row.value as string);
        const body = {
          ...firstRegistration(answer.change),
          topics: Array.from({ length: answer.stored - 1 }, (_, at) => `notifications.team.t${at}`),
          projects: Array.from({ length: 41_000 }, (_, at) => `P${String(at).padStart(9, "0")}`),
        };
        return {
          name: row.name as string,
          want: () => ({ sent: 2, outcome: { type: "closed" } }),
          got: async () => {
            const wire = stubInbox();
            const pending = wire.client.change(
              wire.client.stageChange("register", body as never),
              REQUEST_ID
            );
            wire.answer(row.value as string);
            wire.endChange();
            const ended = await pending;
            return { sent: wire.published.length, outcome: ended };
          },
        };
      }),
  },
  "envelope.json#formats": {
    path: "readEnvelope",
    takes: (row) => row.status === "supported",
    runs: (rows) =>
      rows.map((row) => ({
        name: row.name as string,
        want: () => ({ envelope: REAL_CONTRACTS.decodeEnvelope(row.body as string) }),
        got: () => readEnvelope(BYTES.encode(row.body as string)),
      })),
  },
  "frames.json#decodes": frameRead,
  "frames.json#gap_marker_decodes": frameRead,
  "frames.json#withheld_gap_decodes": frameRead,
  "frames.json#fanout_markers": frameRead,
  "inherited-read.json#frames": frameRead,
  "inherited-read.json#acceptance": frameRead,
  "role-catchup.json#frames": frameRead,
  "position.json#native": {
    path: "natsPositionStore: write, then read",
    runs: (rows) =>
      rows.map((row) => {
        const position = REAL_NATIVE.decodeEnvoyNativePosition(row.value as string);
        return {
          name: row.name as string,
          want: () => ({ written: row.value, read: { revision: 7, position } }),
          got: async () => {
            const writing = stubInbox();
            const write = natsPositionStore(
              writing.inbox,
              row.sid as string,
              row.ctx as string,
              PERIODS
            ).write(position, 6);
            writing.inbox.close();
            await write.catch(() => undefined);
            const reading = stubInbox();
            const read = natsPositionStore(
              reading.inbox,
              row.sid as string,
              row.ctx as string,
              PERIODS
            ).read();
            const stored = natsHeaders();
            stored.set(REAL_NATIVE.NATS_SEQUENCE_HEADER, "7");
            reading.answer(row.value as string, stored);
            return { written: writing.sent(), read: await read };
          },
        };
      }),
  },
  "presence.json#valid": {
    path: "presenceEntry",
    runs: (rows) =>
      rows.map((row) => {
        const {
          protocol: _,
          session_id,
          client_instance_id,
          instance_missing,
          ...metadata
        } = REAL_NATIVE.decodeEnvoyPresence(row.value as string);
        return {
          name: row.name as string,
          want: () => row.value,
          got: () =>
            presenceEntry(session_id, {
              ...metadata,
              ...(instance_missing ? {} : { clientInstanceId: client_instance_id }),
            }).value,
        };
      }),
  },
  "role-receipt-request.json#requests": {
    path: "inboxRoleServiceTransport.receipt",
    takes: tookDecoded,
    runs: (rows) =>
      rows.map((row) => ({
        name: row.name as string,
        want: () => row.request,
        got: async () => {
          const wire = stubInbox();
          const request = REAL_NATIVE.decodeRoleReceiptRequest(row.request as string);
          if (request === undefined) throw new Error("the contracts refuse the vector");
          const pending = inboxRoleServiceTransport(wire.inbox, SID, CTX, PERIODS).receipt(request);
          wire.inbox.close();
          await pending;
          return wire.sent();
        },
      })),
  },
  "receipts.json#answers": {
    path: "inboxRoleServiceTransport.receipt",
    takes: tookDecoded,
    runs: (rows) => {
      const receipt = form("role-receipt-request.json#requests").rows.find(tookDecoded);
      const request = REAL_NATIVE.decodeRoleReceiptRequest(receipt?.request as string);
      if (request === undefined) throw new Error("no receipt request the contracts take");
      return rows.map((row) => {
        const answer = REAL_NATIVE.decodeRoleReceiptAnswer(row.answer as string);
        return {
          name: row.name as string,
          want: () => ({ type: "answer", value: answer }),
          got: async () => {
            const wire = stubInbox();
            const pending = inboxRoleServiceTransport(wire.inbox, SID, CTX, PERIODS).receipt({
              ...request,
              receipt_seq: answer?.receipt_seq ?? request.receipt_seq,
            });
            wire.answer(row.answer as string);
            wire.inbox.close();
            return pending;
          },
        };
      });
    },
  },
  "role-lease-read.json#requests": {
    path: "inboxRoleServiceTransport.leaseRead",
    takes: tookDecoded,
    runs: (rows) =>
      rows.map((row) => ({
        name: row.name as string,
        want: () => row.request,
        got: async () => {
          const wire = stubInbox();
          const request = REAL_NATIVE.decodeRoleLeaseReadRequest(row.request as string);
          if (request === undefined) throw new Error("the contracts refuse the vector");
          const pending = inboxRoleServiceTransport(wire.inbox, SID, CTX, PERIODS).leaseRead(
            request
          );
          wire.inbox.close();
          await pending;
          return wire.sent();
        },
      })),
  },
  "role-lease-read.json#reads": {
    path: "inboxRoleServiceTransport.leaseRead",
    takes: tookDecoded,
    runs: (rows) => {
      const asked = form("role-lease-read.json#requests").rows.find(tookDecoded);
      const request = REAL_NATIVE.decodeRoleLeaseReadRequest(asked?.request as string);
      if (request === undefined) throw new Error("no lease read request the contracts take");
      return rows.map((row) => ({
        name: row.name as string,
        want: () => ({
          type: "answer",
          value: REAL_NATIVE.decodeRoleLeaseRead(row.read as string),
        }),
        got: async () => {
          const wire = stubInbox();
          const pending = inboxRoleServiceTransport(wire.inbox, SID, CTX, PERIODS).leaseRead(
            request
          );
          wire.answer(row.read as string);
          wire.inbox.close();
          return pending;
        },
      }));
    },
  },
  "role-catchup.json#requests": {
    path: "readRoleCatchup",
    runs: (rows) =>
      rows.map((row) => ({
        name: row.name as string,
        want: () => ({ subject: row.subject, body: row.encoded }),
        got: async () => {
          const wire = stubInbox();
          const request = REAL_NATIVE.decodeRoleCatchupRequest(row.encoded as string);
          const pending = readRoleCatchup(
            wire.inbox,
            row.session as string,
            row.context as string,
            request,
            PERIODS
          );
          wire.inbox.close();
          await pending;
          return { subject: wire.published[0]?.subject, body: wire.sent() };
        },
      })),
  },
  "role-catchup.json#answers": {
    path: "readRoleCatchup",
    runs: (rows) => {
      const [asked] = form("role-catchup.json#requests").rows;
      const request = REAL_NATIVE.decodeRoleCatchupRequest(asked?.encoded as string);
      return rows.map((row) => ({
        name: row.name as string,
        want: () => ({
          type: "answer",
          value: REAL_NATIVE.decodeRoleCatchupAnswer(row.encoded as string, request),
        }),
        got: async () => {
          const wire = stubInbox();
          const pending = readRoleCatchup(wire.inbox, SID, CTX, request, PERIODS);
          wire.answer(row.encoded as string);
          wire.inbox.close();
          return pending;
        },
      }));
    },
  },
};

/** Each header name a header block of the shared vectors holds, at any depth of a row. */
function vectorHeaderNames(): Set<string> {
  const names = new Set<string>();
  const visit = (value: unknown): void => {
    if (value === null || typeof value !== "object") return;
    for (const [key, inner] of Object.entries(value)) {
      if (key === "headers" && isHeaderList(inner)) for (const [name] of inner) names.add(name);
      else visit(inner);
    }
  };
  for (const each of FORMS) visit(each.rows);
  return names;
}

const FILES = readLibrary(vectorHeaderNames());

/**
 * Where src/native/ reads or writes JSON or bytes itself, each of a form no shared vector holds or
 * of none. A codec of the library's own needs one of these, or a string that writes a JSON member
 * or names a frame's header, so a path that starts to write or read a form itself fails the census
 * until its form is read through the contracts' codec or added here with what it reads.
 */
const OWN_SITES: readonly string[] = [
  // The bytes of a request text the contracts' encoders wrote.
  "context-change.ts <module> new TextEncoder",
  // JetStream's acknowledgement of a publish, which no contract declares.
  "kv-record.ts readPubAck JSON.parse",
  // Names quoted in an error's text.
  "roles.ts RoleMailboxes.hold JSON.stringify",
  "roles.ts RoleMailboxes.hold JSON.stringify",
  "roles.ts RoleMailboxes.hold JSON.stringify",
  // An agent-stream control, which the contracts' parseAgentStreamHistoryRequest and
  // parseAgentStreamInterrupt read from the JSON.
  "session.ts Session.receiveControl JSON.parse",
  // Strict UTF-8, which every decoder reads its text through.
  "wire-text.ts <module> new TextDecoder",
];

/** The exports a swap of any case stands for. */
const SWAPPED_EXPORTS = new Set(
  Object.keys(CASES).flatMap((name) =>
    (codecsOf(form(name)) ?? []).flatMap((codec) =>
      typeof codec === "string" ? [codec] : ["encodeCatchup", "decodeCatchup"]
    )
  )
);

interface NamedCase {
  readonly file: string;
  /** What the names of the case's rows hold, and how many rows that is. */
  readonly row: string;
  readonly rows: number;
  readonly label: string;
  /** Below the parent's 45 s guard so a wait-deadline failure finishes inside the parent row. */
  readonly timeoutMs: number;
  readonly failure: RegExp;
}

const NAMED_CASES: Readonly<Record<NamedCodecSwap, NamedCase>> = {
  CatchupContextCreation: {
    file: "native-term-marker.test.ts",
    row: CREATION_CODEC_CASE,
    rows: 1,
    label: "the in-parts creation-record scenario",
    timeoutMs: 35_000,
    failure: /"outcome": "new"|context_unknown/,
  },
  "frames.json#mailbox_predecessors": {
    file: "native-term-marker.test.ts",
    row: "(3) a live copy whose Envoy-Mailbox-Predecessor does not parse is dropped and counted before any catch-up read, reaches no host and moves no position; a copy with no such header is then taken",
    rows: 1,
    label: "(3) of native-term-marker.test.ts",
    timeoutMs: 20_000,
    failure: /waiting for the copy dropped/,
  },
  "role-claim.json#answers": {
    file: "native-roles-retention.test.ts",
    row: "role retention cases (14, ",
    rows: 4,
    label: "case 14 of native-roles-retention.test.ts, through holdRole and the start's roles,",
    timeoutMs: 20_000,
    failure: /"outcome"/,
  },
};

const PACKAGE_ROOT = path.join(import.meta.dir, "../..");
const catchupGate = hostGate({ reason: takesServiceRows ? catchupRigMissing() : "" });

async function runNamedCase(
  named: NamedCase,
  tmpdir: string,
  swap: NamedCodecSwap | undefined
): Promise<{ readonly exitCode: number; readonly output: string }> {
  const env: Record<string, string> = {};
  for (const [key, value] of Object.entries(process.env)) {
    if (value !== undefined) env[key] = value;
  }
  env["LEGION_TEST_NATIVE_ROWS"] = "service";
  env["TMPDIR"] = tmpdir;
  env["BUN_RUNTIME_TRANSPILER_CACHE_PATH"] = "0";
  if (named.row === CREATION_CODEC_CASE) env[CREATION_CODEC_RUN] = "1";
  else delete env[CREATION_CODEC_RUN];
  if (swap === undefined) delete env[ENVOY_NATIVE_CODEC_SWAP];
  else env[ENVOY_NATIVE_CODEC_SWAP] = swap;
  const args = [
    process.execPath,
    "test",
    "--timeout",
    String(named.timeoutMs),
    ...(swap === undefined ? [] : ["--preload", CODEC_SWAP_PRELOAD]),
    `./src/__tests__/${named.file}`,
    "-t",
    named.row.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"),
  ];
  const { child, endGroup } = spawnWatched(args, {
    cwd: PACKAGE_ROOT,
    env,
    stdout: "pipe",
    stderr: "pipe",
  });
  try {
    const [exitCode, stdout, stderr] = await settled(
      `${named.file} (${swap ?? "no swap"})`,
      Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ])
    );
    return { exitCode, output: `${stdout}\n${stderr}` };
  } finally {
    endGroup();
    await child.exited.catch(() => {});
  }
}

/** The module's exports with a stand-in for each swapped one, which runs the mutant in place. */
function withStandIns(real: Readonly<Record<string, unknown>>): Record<string, unknown> {
  const out: Record<string, unknown> = { ...real };
  for (const name of SWAPPED_EXPORTS) {
    const exported = real[name];
    if (typeof exported !== "function") continue;
    out[name] = (...args: unknown[]) => (swapped?.get(name) ?? (exported as Fn))(...args);
  }
  return out;
}

describe("the library reaches each wire form only through the contracts' codec", () => {
  // Bun keeps a module mock for the rest of the process, so the stand-ins go in only while this
  // file's rows run, and the real exports go back after them.
  beforeAll(() => {
    mock.module("@legion/contracts/envoy-native", () => withStandIns(NATIVE_EXPORTS));
    mock.module("@legion/contracts", () => withStandIns(CONTRACTS_EXPORTS));
  });
  afterAll(() => {
    mock.module("@legion/contracts/envoy-native", () => REAL_NATIVE);
    mock.module("@legion/contracts", () => REAL_CONTRACTS);
  });

  test("every form of the shared vector files names its codecs, each an export of the contracts, and every case is of a form", () => {
    const names = new Set(FORMS.map((each) => each.name));
    expect({
      withoutCodecs: FORMS.filter((each) => codecsOf(each) === undefined).map((each) => each.name),
      codecsOfNoForm: Object.keys(CODECS).filter((name) => !names.has(name)),
      notExported: Object.values(CODECS)
        .flat()
        .filter((codec): codec is string => typeof codec === "string")
        .filter(
          (codec) => typeof (NATIVE_EXPORTS[codec] ?? CONTRACTS_EXPORTS[codec]) !== "function"
        ),
      casesOfNoForm: [...Object.keys(CASES), ...Object.keys(NAMED_CASES)].filter(
        (name) => !names.has(name)
      ),
    }).toEqual({ withoutCodecs: [], codecsOfNoForm: [], notExported: [], casesOfNoForm: [] });
  });

  for (const shared of FORMS) {
    const kase = CASES[shared.name];
    const codecs = codecsOf(shared) ?? [];
    if (shared.name in NAMED_CASES) continue;
    if (kase === undefined) {
      test(`${shared.name}: no file of src/native/ imports its codec (${codecs.map(codecName).join(", ")})`, () => {
        expect(
          codecs.flatMap((codec) =>
            importersOf(codec, FILES).map((file) => `${file} reaches ${codecName(codec)}`)
          )
        ).toEqual([]);
      });
      continue;
    }
    test(`${shared.name}: ${kase.path} fails each vector when the contracts' codec is swapped, and passes it otherwise`, async () => {
      const rows = shared.rows.filter(kase.takes ?? (() => true));
      const runs = kase.runs(rows);
      expect(runs.length).toBeGreaterThan(0);
      const mutation = mutationOf(rows.map(kase.wire ?? wireOf));
      const mutantsOfForm = mutants(codecs, mutation);
      const mutant = mutation.what;
      for (const run of runs) {
        const got = await outcome(run.got);
        expect({ vector: run.name, got }).toEqual({ vector: run.name, got: run.want(got) });
        swapped = mutantsOfForm;
        let under: unknown;
        try {
          under = await outcome(run.got);
        } finally {
          swapped = undefined;
        }
        expect({ vector: run.name, mutant, under }).not.toEqual({
          vector: run.name,
          mutant,
          under: run.want(got),
        });
      }
    });
  }

  test("src/native/ reads and writes JSON and bytes itself only at its listed sites, and no string of it writes a JSON member or names a frame's header", () => {
    expect({
      sites: FILES.flatMap((file) => file.sites).sort(),
      wireStrings: FILES.flatMap((file) => file.wireStrings),
    }).toEqual({ sites: [...OWN_SITES].sort(), wireStrings: [] });
  });
});

(takesServiceRows ? catchupGate.describe : serviceDescribe.skip)(
  "the named library cases under swapped contracts codecs",
  () => {
    const childTmpdirs = temporaryDirectories("native-library-codecs-swap");

    for (const [formName, named] of Object.entries(NAMED_CASES) as [NamedCodecSwap, NamedCase][]) {
      serviceTest(`${formName}: ${named.label} passes without the swap`, async () => {
        const run = await runNamedCase(named, childTmpdirs(), undefined);
        expect(run.exitCode, run.output).toBe(0);
        expect(run.output).toMatch(new RegExp(`\\b${named.rows} pass\\b`));
        expect(run.output).toMatch(/\b0 fail\b/);
      });

      serviceTest(
        `${formName}: ${named.label} fails when the contracts' codec is swapped`,
        async () => {
          const run = await runNamedCase(named, childTmpdirs(), formName);
          expect(run.exitCode, run.output).not.toBe(0);
          expect(run.output).toMatch(/\b0 pass\b/);
          expect(run.output).toMatch(new RegExp(`\\b${named.rows} fail\\b`));
          expect(run.output).toMatch(named.failure);
        }
      );
    }
  }
);
