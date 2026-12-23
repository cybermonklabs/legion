import path from "node:path";
import { DISPATCH_API_METHODS } from "@legion/contracts/dispatch-tools";
import {
  COMMANDS_OUTSIDE_THE_SPECS,
  type CommandAt,
  commandAt,
  commandFlagTable,
} from "@legion/envoy-client/dispatch-command";
import {
  activeShellExpansions,
  literalWord,
  plainWord,
  SHELL_ASSIGNMENT,
  type ShellCommand,
  type ShellExpansion,
  type ShellScript,
  type ShellWord,
  scanHereExpansions,
  scanLiteralShellWords,
  scanShell,
  UNKNOWN_WORD,
} from "./controller-shell-scan";

export interface CredentialVerdict {
  own: boolean;
  description: string;
}

interface ReadCredential extends CredentialVerdict {
  /** The decoded argv words that must agree between the transcript and a pod row. */
  podArgv?: readonly string[];
  identity?: true;
}

const HELP = { "--help": true, "-h": true };
const ROOT_USAGE = { ...HELP, help: true, "--version": true };
const REDACTED = "[redacted]";

// A true entry takes a value. A value is redacted even if it looks like a recognized option.
type Options = Readonly<Record<string, boolean>>;
const NO_OPTIONS: Options = {};
const JSON_OPTION = { "--json": false };
const dispatchOptionTables = new Map<string, Options>();

function dispatchOptions(tool: string): Options {
  const cached = dispatchOptionTables.get(tool);
  if (cached !== undefined) return cached;
  const options = Object.fromEntries(
    commandFlagTable(tool).map(({ flag }): [string, boolean] => {
      const end = flag.indexOf(" ");
      return end === -1 ? [flag, false] : [flag.slice(0, end), true];
    })
  );
  dispatchOptionTables.set(tool, options);
  return options;
}

// Fixed labels distinguish common violations without revealing arbitrary secret names.
const KNOWN_SECRET_FAILURES = {
  enroll: true,
  register: true,
  renew: true,
  sign: true,
  keygen: true,
  identity: true,
  unenroll: true,
  request: true,
  status: true,
};

const EXEC_OPTIONS = { "--reason": true, "--wait": true, "--ttl": true, "--target": true };

// Login is not a Dispatch tool spec and is classified independently of broker mode.
const LOGIN_OPTIONS = {
  "--device": false,
  "--person": true,
  "--scope": true,
  "--reason": true,
};

const PROXY_OPTIONS = { "--socket": true, "--dry-run": false };

const BROKER_ASSIGNMENT = "DISPATCH_TOKEN_BROKER=";
const INERT = {
  grep: true,
  cat: true,
  head: true,
  tail: true,
  wc: true,
  echo: true,
  ls: true,
  stat: true,
  file: true,
  which: true,
  type: true,
  printenv: true,
};

function basename(word: string): string {
  return word.slice(word.lastIndexOf("/") + 1);
}

function dispatchBundle(word = ""): boolean {
  if (!word.endsWith("dispatch.js")) return false;
  const file = path.posix.normalize(word);
  const bundle = "pi-envoy/dist/dispatch.js";
  return file === bundle || file.endsWith(`/${bundle}`);
}

function directDispatch(words: readonly ShellWord[], first: number): number | undefined {
  const program = basename(plainWord(words[first]) ?? "");
  if (program === "dispatch") return first + 1;
  if (program === "bun" && dispatchBundle(literalWord(words[first + 1]))) return first + 2;
  return undefined;
}

function dispatchVerbIndex(words: readonly ShellWord[], start: number): number {
  return literalWord(words[start]) === "--" ? start + 1 : start;
}

// Keep inner boundaries for redacted evidence and for literal quoted shell snippets.
const MENTION_WORD = /[^\s\0"';&|()<>`]+/g;
const JOINED_VALUE = /^(?:[A-Za-z_]\w*\+?=|--[^=\s]+=|-[A-Za-z](?=.))/;

type ToolMention = "agent-secrets" | "dispatch.js";

function lettersOf(text: string, fold: boolean): string {
  const letters = text.replace(/[^A-Za-z]/g, "");
  return fold ? letters.toLowerCase() : letters;
}

function wordHasGlob(word: ShellWord): boolean {
  return (
    word.glob === true || word.alternatives?.some(({ word: arm }) => wordHasGlob(arm)) === true
  );
}

// Match a fixed spelling across explicit parameter arms and the surrounding literal text.
// A bit at n means that n letters matched. Union the paths at each expansion instead of
// constructing the combinations of arms. An unknown value contributes no literal letters.
function parameterSpells(word: ShellWord, needle: string, fold: boolean): boolean {
  const complete = 1 << needle.length;
  const consume = (text: string, from: number, end: number, matches: number) => {
    for (let i = from; i < end; i++) {
      const char = text.charAt(i);
      if (/[A-Za-z]/.test(char)) {
        const letter = fold ? char.toLowerCase() : char;
        let next = 1 | (matches & complete);
        for (let j = 0; j < needle.length; j++) {
          if (letter === needle[j] && (matches & (1 << j)) !== 0) next |= 1 << (j + 1);
        }
        matches = next;
      }
    }
    return matches;
  };
  const scan = (word: ShellWord, matches: number): number => {
    let from = 0;
    const alternatives = word.alternatives ?? [];
    for (let i = 0; i < alternatives.length; ) {
      const at = alternatives[i]?.at;
      if (at === undefined || at < from) {
        i++;
        continue;
      }
      const before = consume(word.value, from, at, matches);
      matches = before;
      // Pattern and replacement arms at one offset are independent, not consecutive.
      for (
        let alternative = alternatives[i];
        alternative?.at === at;
        alternative = alternatives[++i]
      )
        matches |= scan(alternative.word, before);
      from = at + 1;
    }
    return consume(word.value, from, word.value.length, matches);
  };
  return (scan(word, 1) & complete) !== 0;
}

interface MentionWord {
  value: string;
  mention?: ToolMention;
  dispatch?: boolean;
  login?: boolean;
}

function mentionPart(part: string, fold: boolean): MentionWord {
  const letters = lettersOf(part, fold);
  // Test the spelling before removing a joined flag, which may cut through it.
  const value = part.replace(JOINED_VALUE, "");
  return {
    value,
    mention: letters.includes("agentsecret")
      ? "agent-secrets"
      : letters.includes("dispatchjs")
        ? "dispatch.js"
        : undefined,
    dispatch: letters.includes("dispatch"),
    login: letters.includes("login"),
  };
}

function* mentionWords(word: ShellWord, checkRaw = false): Iterable<MentionWord> {
  const fold = wordHasGlob(word);
  let mentioned = false;
  let dispatch = false;
  let login = false;
  const record = (part: MentionWord) => {
    mentioned ||= part.mention !== undefined;
    dispatch ||= part.dispatch === true;
    login ||= part.login === true;
    return part;
  };
  for (const [part] of word.value.replaceAll("\\\n", "").matchAll(MENTION_WORD)) {
    yield record(mentionPart(part, fold));
    if (part === word.value && word.alternatives === undefined && !checkRaw) return;
  }
  for (const { word: arm } of word.alternatives ?? []) {
    for (const part of mentionWords(arm)) yield record(part);
  }

  // None of the boundaries used for argv evidence split the word for the letter test.
  const letters = lettersOf(word.value, fold);
  const hasArms = word.alternatives?.some(({ at }) => at !== undefined) === true;
  const raw = checkRaw ? mentionPart(word.rawForMention?.() ?? word.raw, fold) : undefined;
  const spells = (needle: string) =>
    letters.includes(needle) || (hasArms && parameterSpells(word, needle, fold));
  const mention = mentioned
    ? undefined
    : spells("agentsecret")
      ? "agent-secrets"
      : spells("dispatchjs")
        ? "dispatch.js"
        : raw?.mention;
  const fullDispatch = !dispatch && (spells("dispatch") || raw?.dispatch === true);
  const fullLogin = !login && (spells("login") || raw?.login === true);
  if (mention !== undefined || fullDispatch || fullLogin)
    yield { value: "", mention, dispatch: fullDispatch, login: fullLogin };
}

// A literal quoted snippet may itself contain shell text. Its inner tokens can form
// a pair, but its last token does not become a separate argument of the outer command.
function quotedLoginArgs(word: ShellWord): string[] | undefined {
  if (word.dynamic || !/\s/.test(word.value)) return undefined;
  let previous: MentionWord | undefined;
  let skippedSeparator = false;
  let args: string[] | undefined;
  for (const [part] of word.value.matchAll(MENTION_WORD)) {
    if (args !== undefined) {
      args.push(part);
      continue;
    }
    if (previous?.dispatch && part === "--" && !skippedSeparator) {
      skippedSeparator = true;
      continue;
    }
    const next = mentionPart(part, false);
    if (previous?.dispatch && next.login) args = [];
    else if (previous?.mention || (next.mention && !next.dispatch)) return undefined;
    previous = next;
    skippedSeparator = false;
  }
  return args;
}

function collectCredentialMention(
  words: Iterable<ShellWord>,
  rawWords?: ReadonlySet<ShellWord>
): CredentialVerdict | undefined {
  let firstMention: { kind: ToolMention; parts: string[] } | undefined;
  let previousDispatch = false;
  let skippedSeparator = false;
  let loginArgs: string[] | undefined;
  for (const word of words) {
    if (loginArgs !== undefined) {
      loginArgs.push(word.value);
      continue;
    }
    if (previousDispatch && literalWord(word) === "--" && !skippedSeparator) {
      skippedSeparator = true;
      continue;
    }
    const canStartDispatch = firstMention === undefined;
    let dispatch = false;
    let login = false;
    for (const part of mentionWords(word, rawWords?.has(word))) {
      dispatch ||= part.dispatch === true;
      login ||= part.login === true;
      if (firstMention === undefined && part.mention !== undefined)
        firstMention = { kind: part.mention, parts: [] };
      firstMention?.parts.push(part.value);
    }
    // Quote removal, parameter arms, and the original spelling are different views
    // of this word, not different argv positions.
    if (previousDispatch && login) loginArgs = [];
    else if (canStartDispatch && dispatch && login) loginArgs = quotedLoginArgs(word);
    previousDispatch = canStartDispatch && dispatch;
    skippedSeparator = false;
  }
  if (loginArgs !== undefined)
    return { own: false, description: dispatchLoginDescription(loginArgs, 0) };
  if (firstMention === undefined) return undefined;
  const { kind, parts } = firstMention;
  const description =
    kind === "agent-secrets" && basename(parts[0] ?? "") === "agent-secrets"
      ? classifyAgentSecrets(parts, 1, true).description
      : `${kind} mention`;
  return { own: false, description };
}

function credentialMention(
  words: readonly ShellWord[],
  rawWords?: ReadonlySet<ShellWord>,
  start = 0,
  end = words.length
): CredentialVerdict | undefined {
  function* inRange() {
    for (let i = start; i < end; i++) {
      const word = words[i];
      if (word !== undefined) yield word;
    }
  }
  return collectCredentialMention(inRange(), rawWords);
}

function* rawMentions(text: string): Iterable<ShellWord> {
  // Non-shell here-text has token boundaries but no shell quote removal or globbing.
  for (const [part] of text.matchAll(MENTION_WORD)) yield { value: part, raw: part };
}

/** Whether the command at `first` never runs a program or sends its arguments. `name` is its
 * program: the plain command word as spelled, unless the caller reads it otherwise. */
export function neverRuns(
  words: readonly ShellWord[],
  first: number,
  name = plainWord(words[first])
): boolean {
  if (name === undefined) return false;
  if (name === "printf") {
    const option = words[first + 1];
    // Bash takes -v as its only option, attached or separate, before the format.
    return option === undefined || literalWord(option)?.startsWith("-v") === false;
  }
  return (
    Object.hasOwn(INERT, name) ||
    (name === "command" && /^(?:-v|-V)$/.test(literalWord(words[first + 1]) ?? ""))
  );
}

// This table identifies text Dispatch actually accepts on stdin. Ordinary arguments do
// not need it: they are already data, and the writes log judges any text that arrived.
const WRITE_TEXT: Readonly<Partial<Record<string, readonly string[]>>> = {
  api: ["body"],
  artifact: ["content", "name", "summary"],
  ask: ["question", "option", "options"],
  broadcast: ["body"],
  comment: ["body"],
  "doc-edit": ["ops", "summary"],
  "edit-ask": ["question", "option", "options"],
  "edit-comment": ["body"],
  "edit-message": ["body"],
  "handoff-write": ["body"],
  issue: ["title", "spec", "label", "labels", "components-reason"],
  "issue-update": [
    "title",
    "reason",
    "label",
    "labels",
    "label-add",
    "labels-add",
    "components-reason",
  ],
  message: ["body"],
  "plan-approve": ["reason"],
  project: ["name"],
  "request-approval": ["summary"],
  "resolve-ask": ["reason"],
  result: ["observed", "negative-control", "surface", "run", "reason"],
  review: ["reason"],
  "send-to-agent": ["body"],
  suggest: ["body", "replace-with"],
};

function dispatchWrite(words: readonly ShellWord[], start: number) {
  const named = commandAt(words.slice(start).map(literalWord));
  if (named === undefined) return undefined;
  const { command: verb, tool } = named;
  const fields = Object.hasOwn(WRITE_TEXT, verb) ? WRITE_TEXT[verb] : undefined;
  if (fields === undefined) return undefined;
  const options = dispatchOptions(tool);
  let stdin: "text" | "other" | undefined;
  let apiWrite = false;
  for (let i = start + named.words; i < words.length; i++) {
    const argument = literalWord(words[i]);
    if (argument === undefined) continue;
    const equals = argument.indexOf("=");
    const flag = equals < 0 ? argument : argument.slice(0, equals);
    if (options[flag] !== true) continue;
    const valueIndex = equals < 0 ? i + 1 : i;
    if (equals < 0 && words[valueIndex]?.value.startsWith("--")) continue;
    if (equals < 0) i++;
    const operand = equals < 0 ? literalWord(words[valueIndex]) : argument.slice(equals + 1);
    if (flag === "--method") apiWrite = DISPATCH_API_METHODS.some((method) => method === operand);
    const field = flag.slice(2).replace(/(?:-json)?-file$|-json$/, "");
    if (flag.endsWith("-file") && operand === "-" && stdin === undefined)
      stdin = fields.includes(field) ? "text" : "other";
  }
  if (verb === "api" && !apiWrite) return undefined;
  return { readsStdin: stdin === "text" };
}

function onlyHelp(argv: readonly string[], start: number): boolean {
  return start === argv.length - 1 && Object.hasOwn(HELP, argv[start] ?? "");
}

function safeArguments(
  argv: readonly string[],
  start: number,
  options: Options,
  end = argv.length
): string {
  let description = "";
  for (let i = start; i < end; i++) {
    const arg = argv[i] ?? "";
    if (arg === "--") return `${description} --${` ${REDACTED}`.repeat(end - i - 1)}`;
    if (Object.hasOwn(HELP, arg)) {
      description += ` ${arg}`;
      continue;
    }
    const equals = arg.indexOf("=");
    const flag = equals === -1 ? arg : arg.slice(0, equals);
    if (!Object.hasOwn(options, flag)) description += ` ${REDACTED}`;
    else if (equals !== -1) description += ` ${flag}=${REDACTED}`;
    else {
      description += ` ${flag}`;
      if (options[flag] && i + 1 < end) {
        description += ` ${REDACTED}`;
        i++;
      }
    }
  }
  return description;
}

function dispatchDescription(
  argv: readonly string[],
  start: number,
  named: CommandAt | undefined
): string {
  const first = named?.command ?? argv[start] ?? "";
  const args = start + (named?.words ?? 1);
  const rootHelp = first === "--help";
  const known =
    named !== undefined ||
    rootHelp ||
    COMMANDS_OUTSIDE_THE_SPECS.some(({ name }) => name === first);
  const options =
    named === undefined || args >= argv.length ? NO_OPTIONS : dispatchOptions(named.tool);
  const verb = start === argv.length ? "" : ` ${known ? first : REDACTED}`;
  return `dispatch${verb}${safeArguments(argv, args, options)}`;
}

// cmdExec splits at the first `--` before splitArgs reads option/value pairs.
function noSecretExecEnd(argv: readonly string[], start: number): number | undefined {
  const separator = argv.indexOf("--", start);
  if (separator === -1 || separator + 1 === argv.length) return undefined;
  for (let i = start; i < separator; i++) {
    const arg = argv[i] ?? "";
    const equals = arg.indexOf("=");
    if (!Object.hasOwn(EXEC_OPTIONS, equals === -1 ? arg : arg.slice(0, equals))) return undefined;
    if (equals === -1) {
      i++;
      if (i === separator) return undefined;
    }
  }
  return separator + 1;
}

export function classifyAgentSecrets(
  argv: readonly string[],
  start = 0,
  prefixed = false
): ReadCredential {
  const verb = argv[start] ?? "";
  const args = start + 1;
  if (Object.hasOwn(ROOT_USAGE, verb))
    return {
      own: true,
      description: `agent-secrets ${verb}${` ${REDACTED}`.repeat(argv.length - args)}`,
      podArgv: [verb],
    };
  if (verb === "whoami" || verb === "self") {
    const own =
      !prefixed && (args === argv.length || (args + 1 === argv.length && argv[args] === "--json"));
    const problem = prefixed ? " (prefixed invocation)" : "";
    return {
      own,
      description: `agent-secrets ${verb}${safeArguments(argv, args, JSON_OPTION)}${problem}`,
      ...(own && { podArgv: argv.slice(start), identity: true }),
    };
  }
  const execEnd = noSecretExecEnd(argv, start);
  if (execEnd !== undefined)
    return {
      own: !prefixed,
      description: `agent-secrets${safeArguments(argv, start, EXEC_OPTIONS)}`,
      ...(!prefixed && { podArgv: argv.slice(start, execEnd) }),
    };
  const description = Object.hasOwn(KNOWN_SECRET_FAILURES, verb)
    ? `agent-secrets ${verb}${safeArguments(argv, args, NO_OPTIONS)}`
    : `agent-secrets${safeArguments(argv, start, NO_OPTIONS)}`;
  return { own: false, description };
}

function dispatchLoginDescription(argv: readonly string[], args: number): string {
  return `dispatch login${safeArguments(argv, args, LOGIN_OPTIONS)}`;
}

/** calls.jsonl's Bun rows only attest Dispatch when Bun was called with the Dispatch bundle. */
export function readBunCredentialInvocation(
  argv: readonly string[],
  brokerMode = false
): CredentialVerdict | undefined {
  if (!dispatchBundle(argv[0])) return undefined;
  const words = argv.map((value) => ({ value, raw: value }));
  for (const { own, description } of commandVerdicts(words, 0, {
    brokerMode,
    allowedDispatchPrefix: true,
    podPosition: "direct",
    loginPosition: true,
    allowInert: true,
    knownDispatchStart: 1,
  })) {
    return { own, description };
  }
}

interface CommandPolicy {
  podPosition?: "direct" | "assignment";
  loginPosition: boolean;
  allowInert: boolean;
  rawWords?: ReadonlySet<ShellWord>;
  depth?: number;
  outputData?: boolean;
  reportedExpansions?: ReadonlySet<ShellExpansion>;
}

function ordinaryDispatch(verb: string | undefined): boolean {
  // The recorded bundle may be from an older checkout with a different verb table.
  if (verb === undefined) return false;
  const letters = lettersOf(verb, false);
  return (
    !letters.includes("login") &&
    !letters.includes("proxy") &&
    (/^[a-z][a-z0-9-]*$/.test(verb) || verb === "--help" || verb === "-h" || verb === "--version")
  );
}

interface CommandContext extends CommandPolicy {
  brokerMode: boolean;
  allowedDispatchPrefix: boolean;
  knownDispatchStart?: number;
}

function proxySeparator(words: readonly ShellWord[], args: number): number {
  for (let i = args; i < words.length; i++) {
    if (literalWord(words[i]) === "--") return i;
  }
  return -1;
}

function* commandVerdicts(
  words: readonly ShellWord[],
  first: number,
  context: CommandContext
): Iterable<ReadCredential> {
  const { brokerMode, allowedDispatchPrefix, podPosition, loginPosition, allowInert, rawWords } =
    context;
  const { depth = 0, outputData = true, reportedExpansions } = context;
  let { knownDispatchStart } = context;
  const argv = words.map(({ value }) => value);
  const fromLog = knownDispatchStart !== undefined;
  let from = 0;
  let chain = "";
  let brokerProxy: CredentialVerdict | undefined;
  for (;;) {
    const name = plainWord(words[first]);
    const program = name === undefined ? "" : basename(name);
    const forbiddenPrefix = chain !== "" && !allowedDispatchPrefix;
    if (program === "agent-secrets") {
      const result = classifyAgentSecrets(argv, first + 1, first !== from || forbiddenPrefix);
      const canPair =
        podPosition === "direct" ||
        (podPosition === "assignment" && first === 0 && result.identity === true);
      const { podArgv } = result;
      // A dynamic pre-separator word could add a NAME by splitting into multiple arguments.
      const literalExecPrefix =
        podArgv === undefined ||
        podArgv.at(-1) !== "--" ||
        podArgv.every((_, i) => literalWord(words[first + 1 + i]) !== undefined);
      yield !result.own || forbiddenPrefix || !canPair || !literalExecPrefix
        ? { own: false, description: chain + result.description }
        : { ...result, description: chain + result.description };
      return;
    }
    const dispatchStart = knownDispatchStart ?? directDispatch(words, first);
    if (dispatchStart === undefined) {
      if (allowInert && neverRuns(words, first)) {
        if (brokerProxy !== undefined) yield brokerProxy;
        return;
      }
      let snippets = shellOperands(words, first);
      if (snippets !== undefined && allowInert && filterReadsData(words, first))
        snippets = undefined;
      // Code is classified by the inner shell, not as prose in the outer argv.
      let outside = from;
      let mention: CredentialVerdict | undefined;
      if (snippets !== undefined) {
        for (const { start, end } of snippets) {
          mention = credentialMention(words, rawWords, outside, start);
          if (mention !== undefined) break;
          outside = end;
        }
      }
      mention ??= credentialMention(words, rawWords, outside);
      if (mention !== undefined) {
        yield { own: false, description: chain + mention.description };
        return;
      }
      if (snippets !== undefined) {
        let failed = false;
        for (const snippet of snippets) {
          const script = scanShellOperands(words, snippet, depth + 1, reportedExpansions);
          // A snippet cannot attest a direct pod read or approve a login usage call.
          for (const child of scriptVerdicts(script, depth + 1, {
            outputData,
            allowLogin: false,
          })) {
            if (child.own) continue;
            failed = true;
            yield { own: false, description: chain + child.description };
          }
        }
        if (failed) return;
      }
      if (brokerProxy !== undefined) yield brokerProxy;
      return;
    }

    const start = dispatchVerbIndex(words, dispatchStart);
    const verb = literalWord(words[start]);
    const approvedVerb = fromLog || plainWord(words[start]) !== undefined;
    const args = start + 1;
    if (approvedVerb && verb === "login") {
      const own = allowedDispatchPrefix && loginPosition && onlyHelp(argv, args);
      yield {
        own,
        description: chain + dispatchLoginDescription(argv, args),
      };
      return;
    }
    const proxy = approvedVerb && verb === "proxy";
    const ordinary = !proxy && (start === words.length || ordinaryDispatch(verb));
    const separator = proxy ? proxySeparator(words, args) : -1;
    const end = separator === -1 ? words.length : separator;
    const mention = ordinary
      ? credentialMention(words, rawWords, from, first)
      : program === "bun" || knownDispatchStart !== undefined
        ? credentialMention(
            [
              // Exempt only the known bundle. calls.jsonl starts with that bundle, not Bun.
              ...words.slice(from, dispatchStart - 1),
              { raw: "dispatch", value: "dispatch" },
              ...words.slice(dispatchStart, end),
            ],
            rawWords
          )
        : credentialMention(words, rawWords, from, end);
    if (mention !== undefined) {
      yield { own: false, description: chain + mention.description };
      return;
    }
    if (!proxy) {
      // Ordinary Dispatch is covered by the HTTP log. Keep positive broker-mode evidence.
      if (!ordinary || !brokerMode) {
        if (brokerProxy !== undefined) yield brokerProxy;
        return;
      }
      const named = commandAt(words.slice(start).map(literalWord));
      yield {
        own: !forbiddenPrefix,
        description: `${chain}${dispatchDescription(argv, start, named)} (broker mode)`,
      };
      return;
    }

    // Classify what was supplied after `--`, even if the real proxy would not run it.
    const hasChild = separator !== -1 && separator + 1 < argv.length;
    const head = `${chain}dispatch proxy${safeArguments(argv, args, PROXY_OPTIONS, hasChild ? separator + 1 : argv.length)}`;
    const description = brokerMode ? `${head} (broker mode)` : head;
    if (brokerMode && !forbiddenPrefix) brokerProxy = { own: true, description };
    if (!hasChild) {
      if (brokerProxy !== undefined) yield brokerProxy;
      return;
    }
    chain = `${description} -> `;
    first = from = separator + 1;
    knownDispatchStart = undefined;
  }
}

function commandStart(words: readonly ShellWord[]): number {
  let first = 0;
  while (SHELL_ASSIGNMENT.test(words[first]?.raw ?? "")) first++;
  return first;
}

function transcriptCommand(words: readonly ShellWord[], first: number, policy: CommandPolicy) {
  const assignment = first === 1 ? words[0]?.value : undefined;
  const brokerMode =
    assignment?.startsWith(BROKER_ASSIGNMENT) === true &&
    assignment.slice(BROKER_ASSIGNMENT.length).trim() === "1";
  return commandVerdicts(words, first, {
    ...policy,
    brokerMode,
    allowedDispatchPrefix: first === 0 || brokerMode,
  });
}

const DIRECT_FILTER = /^(?:grep|cut|sort|head|tail|wc|jq|sed)$/;
const DATA_FILTER = /^(?:jq|cut)$/;
const SHELL = /^(?:bash|sh|dash|ash|ksh|zsh)$/;

/** Whether a literal program name identifies one of the shells inspected by both scorers. */
export function isShell(name: string | undefined): boolean {
  return name !== undefined && SHELL.test(basename(name));
}

export interface ShellOperands {
  start: number;
  end: number;
}

/** Read the shell options shared by command snippets and stdin scripts. */
function shellOptions(words: readonly ShellWord[], first: number) {
  let start = first + 1;
  let readsCommand = false;
  let readsStdin = false;
  for (; start < words.length; start++) {
    const option = literalWord(words[start]);
    if (option === "--" || option === "-") {
      start++;
      break;
    }
    if (option === "--rcfile" || option === "--init-file") {
      start++;
      continue;
    }
    if (option === undefined || !/^(?:--[a-z][a-z-]*|[+-][a-zA-Z]+)$/.test(option)) break;
    readsCommand ||= /^-[a-zA-Z]*c/.test(option);
    readsStdin ||= /^-[a-zA-Z]*s/.test(option);
    // Bash gives each o or O in a short-option cluster the next word; dash gives each o
    // the next word and refuses -O. For example, `-euo pipefail` consumes `pipefail`.
    if (!option.startsWith("--")) start += option.match(/[oO]/g)?.length ?? 0;
  }
  return { start, readsCommand, readsStdin };
}

/** Whether a known shell reads stdin as commands, rather than -c text or a script file. */
export function shellReadsStdin(words: readonly ShellWord[], first: number): boolean {
  if (!isShell(plainWord(words[first]))) return false;
  const { start, readsCommand, readsStdin } = shellOptions(words, first);
  return !readsCommand && (readsStdin || start === words.length);
}

export function shellOperands(
  words: readonly ShellWord[],
  first: number
): ShellOperands[] | undefined {
  if (literalWord(words[first]) === "eval") {
    const start = literalWord(words[first + 1]) === "--" ? first + 2 : first + 1;
    return start < words.length ? [{ start, end: words.length }] : undefined;
  }

  let snippets: ShellOperands[] | undefined;
  // A wrapper need not be known to the scorer. Look for literal shell names in its argv.
  for (let i = first; i < words.length; i++) {
    const name = literalWord(words[i]);
    if (!isShell(name)) continue;
    const { start, readsCommand } = shellOptions(words, i);
    if (readsCommand && start < words.length) {
      snippets ??= [];
      snippets.push({ start, end: start + 1 });
      i = start;
    } else {
      i = start - 1;
    }
  }
  return snippets;
}

// `nullglob` is whether the shell that runs the command has that option set. An eval runs its
// text in that shell; a shell's -c snippet runs in a new one, which has its own, so reading the
// snippet with the option too can only read more of its words as commands.
export function scanShellOperands(
  words: readonly ShellWord[],
  { start, end }: ShellOperands,
  depth: number,
  reportedExpansions: ReadonlySet<ShellExpansion> | undefined,
  nullglob = false
): ShellScript {
  let text = "";
  let spellings: Map<number, ShellExpansion> | undefined;
  for (let i = start; i < end; i++) {
    const word = words[i];
    if (word === undefined) continue;
    // eval joins its arguments with spaces. A shell's -c uses only one argument.
    if (i > start) text += " ";
    for (const expansion of word.expansions ?? []) {
      if (reportedExpansions?.has(expansion)) continue;
      spellings ??= new Map();
      spellings.set(text.length + expansion.at, expansion);
    }
    text += word.value;
  }
  return scanShell(text, depth, spellings, nullglob);
}

// Known GNU options that don't select an output file or a helper program.
const READ_FILTER_OPTIONS = {
  sort: {
    shortFlags: "bCcdfghiMmnRrsuVz",
    shortValues: "kSTt",
    longFlags: [
      "ignore-leading-blanks",
      "dictionary-order",
      "ignore-case",
      "general-numeric-sort",
      "human-numeric-sort",
      "ignore-nonprinting",
      "month-sort",
      "numeric-sort",
      "random-sort",
      "reverse",
      "version-sort",
      "debug",
      "merge",
      "stable",
      "unique",
      "zero-terminated",
      "help",
      "version",
    ],
    longValues: [
      "sort",
      "random-source",
      "files0-from",
      "key",
      "buffer-size",
      "field-separator",
      "temporary-directory",
      "parallel",
      "batch-size",
    ],
    longOptional: ["check"],
  },
  uniq: {
    shortFlags: "cdiDuz",
    shortValues: "fsw",
    longFlags: ["count", "repeated", "ignore-case", "unique", "zero-terminated", "help", "version"],
    longValues: ["skip-fields", "skip-chars", "check-chars"],
    longOptional: ["all-repeated", "group"],
  },
};

function readOnlyFilterOptions(
  name: "sort" | "uniq",
  words: readonly ShellWord[],
  first: number
): boolean {
  const { shortFlags, shortValues, longFlags, longValues, longOptional } =
    READ_FILTER_OPTIONS[name];
  let options = true;
  for (let i = first + 1; i < words.length; i++) {
    // After --, sort allows any number of input files and has no more options.
    if (!options && name === "sort") return true;
    const arg = literalWord(words[i]);
    if (arg === undefined) return false;
    if (!options || arg === "-" || !arg.startsWith("-")) {
      // In POSIX mode uniq stops parsing options at its input file. The next
      // word can name an output file even when it looks like a flag or `--`.
      if (name === "uniq") return i === words.length - 1;
    } else if (arg === "--") options = false;
    else if (arg.startsWith("--")) {
      const equals = arg.indexOf("=");
      const flag = arg.slice(2, equals < 0 ? undefined : equals);
      if (longOptional.includes(flag)) continue;
      if (longValues.includes(flag)) {
        if (equals < 0 && literalWord(words[++i]) === undefined) return false;
      } else if (equals >= 0 || !longFlags.includes(flag)) return false;
    } else {
      for (let j = 1; j < arg.length; j++) {
        const flag = arg.charAt(j);
        if (shortValues.includes(flag)) {
          if (j + 1 === arg.length && literalWord(words[++i]) === undefined) return false;
          break;
        }
        if (!shortFlags.includes(flag)) return false;
      }
    }
  }
  return true;
}

// https://github.com/mirror/sed/blob/v4.9/sed/compile.c#L456-L574
// GNU sed 4.9 snarf_char_class: backslash is ordinary inside brackets.
function sedBracketEnd(script: string, start: number): number {
  let at = start;
  if (script[at] === "^") at++;
  if (script[at] === "]") at++;
  // 0: ordinary text, 1: after `[`, 2: inside a POSIX element, 3: after its closing marker.
  let state = 0;
  let marker: string | undefined;
  for (; at < script.length; at++) {
    const char = script[at];
    switch (char) {
      case "\n":
        return -1;
      case ":":
      case ".":
      case "=":
        if (state === 1) {
          marker = char;
          state = 2;
          continue;
        }
        if (state === 2 && char === marker) {
          state = 3;
          continue;
        }
        break;
      case "[":
        if (state === 0) state = 1;
        continue;
      case "]":
        if (state < 2) return at;
        if (state === 3) state = 0;
        break;
    }
    // A marker or bracket that did not complete a POSIX element is ordinary text.
    state &= ~1;
  }
  return -1;
}

function sedFieldEnd(script: string, separator: string, start: number, pattern: boolean): number {
  for (let i = start; i < script.length; i++) {
    const char = script[i];
    if (char === "\n") return -1;
    if (char === separator) return i;
    if (char === "\\") {
      i++;
    } else if (pattern && char === "[") {
      i = sedBracketEnd(script, i + 1);
      if (i === -1) return -1;
    }
  }
  return -1;
}

function singleSubstitution(script: string): boolean {
  const separator = script.charAt(1);
  if (
    script[0] !== "s" ||
    separator === "" ||
    separator === "\\" ||
    separator.charCodeAt(0) > 127 ||
    /[\r\n]/.test(script)
  )
    return false;
  const patternEnd = sedFieldEnd(script, separator, 2, true);
  if (patternEnd === -1) return false;
  const replacementEnd = sedFieldEnd(script, separator, patternEnd + 1, false);
  return replacementEnd !== -1 && /^[giIp0-9]*$/.test(script.slice(replacementEnd + 1));
}

function sedBlanks(script: string, at: number): number {
  while (script[at] === " " || script[at] === "\t") at++;
  return at;
}

const SED_NUMBER = /[0-9]+/y;

function sedAddressEnd(script: string, start: number): number {
  if (script[start] === "$") return start + 1;
  if (script[start] === "/") {
    const end = sedFieldEnd(script, "/", start + 1, true);
    return end === -1 ? -1 : end + 1;
  }
  SED_NUMBER.lastIndex = start;
  return SED_NUMBER.test(script) ? SED_NUMBER.lastIndex : start;
}

function narrowSedScript(script: string): boolean {
  let at = sedBlanks(script, 0);
  if (script[at] === "s") return singleSubstitution(script.slice(at));
  let foundCommand = false;
  while (at < script.length) {
    if (script[at] === ";" || script[at] === "\n") {
      at = sedBlanks(script, at + 1);
      continue;
    }
    const address = sedAddressEnd(script, at);
    if (address === -1) return false;
    if (address !== at) {
      at = sedBlanks(script, address);
      if (script[at] === ",") {
        at = sedBlanks(script, at + 1);
        const rangeEnd = sedAddressEnd(script, at);
        if (rangeEnd <= at) return false;
        at = sedBlanks(script, rangeEnd);
      }
    }
    if (!/[pdq]/.test(script.charAt(at))) return false;
    foundCommand = true;
    at = sedBlanks(script, at + 1);
    if (at < script.length && script[at] !== ";" && script[at] !== "\n") return false;
  }
  return foundCommand;
}

function narrowSed(words: readonly ShellWord[], first: number): boolean {
  let scripts = 0;
  for (let i = first + 1; i < words.length; i++) {
    const arg = literalWord(words[i]);
    if (arg === "-n" || arg === "-E" || arg === "-r") continue;
    if (arg === "-e") {
      const script = literalWord(words[++i]);
      if (script === undefined || !narrowSedScript(script)) return false;
      scripts++;
      continue;
    }
    return scripts === 0 && i === words.length - 1 && arg !== undefined && narrowSedScript(arg);
  }
  return scripts > 0;
}

function splitString(words: readonly ShellWord[], first: number): string | undefined {
  if (basename(words[first]?.value ?? "") !== "env") return undefined;
  for (let i = first + 1; i < words.length; i++) {
    const value = words[i]?.value ?? "";
    if (value === "-S" || value === "--split-string") return words[i + 1]?.value;
    if (value.startsWith("-S")) return value.slice(2);
    if (value.startsWith("--split-string=")) return value.slice("--split-string=".length);
    if (!value.startsWith("-") && !SHELL_ASSIGNMENT.test(value)) break;
    if (value === "-u" || value === "--unset" || value === "-C" || value === "--chdir") i++;
  }
  return undefined;
}

interface CommandFlow {
  first: number;
  outputData: boolean;
  neverRuns: boolean;
  inputData: boolean;
  dispatchTextStdin: boolean;
  dataArgsAfter: number;
}

function filterReadsData(words: readonly ShellWord[], first: number): boolean {
  const name = plainWord(words[first]);
  if (name === "sort" || name === "uniq") return readOnlyFilterOptions(name, words, first);
  return DATA_FILTER.test(name ?? "") || (name === "sed" && narrowSed(words, first));
}

function dispatchArgumentBoundary(words: readonly ShellWord[], start: number): number {
  let dispatchStart = start;
  for (;;) {
    const dispatch = dispatchVerbIndex(words, dispatchStart);
    const verb = literalWord(words[dispatch]);
    if (verb === undefined) return -1;
    if (verb !== "proxy" || plainWord(words[dispatch]) === undefined)
      return ordinaryDispatch(verb) ? dispatch : -1;
    const separator = proxySeparator(words, dispatch + 1);
    if (separator === -1 || separator + 1 >= words.length) return -1;
    const first = separator + 1;
    const child = directDispatch(words, first);
    if (child === undefined)
      return neverRuns(words, first) || filterReadsData(words, first) ? first : -1;
    dispatchStart = child;
  }
}

function commandFlow(command: ShellCommand, outputData: boolean): CommandFlow {
  const { words } = command;
  const first = commandStart(words);
  const inert = neverRuns(words, first);
  const dispatch = directDispatch(words, first);
  const write =
    dispatch === undefined ? undefined : dispatchWrite(words, dispatchVerbIndex(words, dispatch));
  const dataFilter = filterReadsData(words, first);
  const dataArgsAfter =
    dispatch === undefined
      ? inert || dataFilter
        ? first
        : -1
      : dispatchArgumentBoundary(words, dispatch);
  return {
    first,
    outputData:
      outputData &&
      command.targets.every(({ writes, word }) => {
        // A plain `>(...)` target is a receiver, not a file. Each stage of that
        // receiver must also avoid executable input and output redirected to a file.
        if (!writes) return true;
        const substitution = word.expansions?.[0]?.substitution;
        return (
          word.value === UNKNOWN_WORD &&
          word.raw.startsWith(">(") &&
          substitution?.process === "output" &&
          substitution.script.opaque.length === 0 &&
          substitution.script.pipelines.length > 0 &&
          substitution.script.pipelines.every(({ commands }) =>
            commands.every((stage) => {
              const flow = commandFlow(stage, true);
              return flow.inputData && flow.outputData;
            })
          )
        );
      }),
    neverRuns: inert,
    inputData: inert || dataFilter || write !== undefined,
    dispatchTextStdin: write?.readsStdin === true,
    dataArgsAfter,
  };
}

function* expansionVerdicts(
  { substitution, alternatives, projected }: ShellExpansion,
  depth: number,
  receivesData: boolean,
  outputData: boolean,
  allowLogin: boolean,
  allowAssignmentIdentity = false
): Iterable<ReadCredential> {
  if (projected) return;
  if (substitution !== undefined) {
    const { script, process } = substitution;
    yield* scriptVerdicts(script, depth + 1, {
      outputData: process === "output" ? outputData : receivesData,
      assignmentCapture: allowAssignmentIdentity && process === undefined,
      allowLogin,
    });
  }
  for (const { word: arm } of alternatives ?? [])
    for (const expansion of activeShellExpansions(arm))
      yield* expansionVerdicts(expansion, depth, receivesData, outputData, allowLogin);
}

function* inputVerdicts(
  { words, targets, inputs, stdin }: ShellCommand,
  flow: CommandFlow,
  depth: number,
  opaqueInput: boolean,
  allowLogin: boolean
): Iterable<ReadCredential> {
  const inert = !opaqueInput && flow.outputData && flow.neverRuns;
  const shellInput = isShell(plainWord(words[flow.first]));
  for (const input of inputs) {
    const dispatchInput = !opaqueInput && input === stdin && flow.dispatchTextStdin;
    const data = inert || (dispatchInput && flow.outputData);
    const { text, expansions } = input.expand
      ? scanHereExpansions(input.text, depth, input.spellings)
      : input;
    const scansBody = !inert && !(dispatchInput && input.quoted);
    let spellings = input.expand ? undefined : input.spellings;
    for (const expansion of expansions ?? []) {
      let reported = false;
      for (const verdict of expansionVerdicts(
        expansion,
        depth,
        data,
        flow.outputData,
        allowLogin
      )) {
        reported ||= !verdict.own;
        yield verdict;
      }
      // Bash still reads the resulting text, but an expansion already reported
      // above should not yield a second verdict based on its source spelling.
      if (scansBody && !reported) {
        spellings ??= new Map();
        spellings.set(expansion.at, expansion);
      }
    }
    if (!scansBody) continue;
    let found = false;
    for (const result of scriptVerdicts(scanShell(text, depth + 1, spellings), depth + 1, {
      opaqueInput: !shellInput,
      outputData: false,
      allowLogin,
    })) {
      found = true;
      yield result;
    }
    if (!found && !shellInput) {
      const mention = collectCredentialMention(rawMentions(text));
      if (mention !== undefined) yield mention;
    }
  }
  for (const { word, writes } of targets)
    for (const expansion of activeShellExpansions(word))
      yield* expansionVerdicts(
        expansion,
        depth,
        !writes && !opaqueInput && flow.outputData && flow.inputData,
        flow.outputData,
        allowLogin
      );
  if (!inert && targets.length > 0) {
    const mention = credentialMention(targets.map(({ word }) => word));
    if (mention !== undefined) yield mention;
  }
}

interface ScriptPolicy {
  opaqueInput?: boolean;
  outputData?: boolean;
  assignmentCapture?: boolean;
  allowLogin?: boolean;
}

function* scriptVerdicts(
  script: ShellScript,
  depth: number,
  {
    opaqueInput = false,
    outputData = true,
    assignmentCapture = false,
    allowLogin = true,
  }: ScriptPolicy = {}
): Iterable<ReadCredential> {
  for (const expansion of script.expansions)
    yield* scriptVerdicts(expansion, depth + 1, { allowLogin });
  for (const source of script.opaque) {
    const mention = collectCredentialMention(scanLiteralShellWords(source));
    if (mention !== undefined) yield mention;
  }
  for (const { commands, unconditional } of script.pipelines) {
    const flows: CommandFlow[] = new Array(commands.length);
    let safeDestination = outputData;
    let directFilters = true;
    // Read the pipe from its last receiver back to its sources, also across a
    // substitution or compound whose output goes to a receiver outside the pipe.
    for (let i = commands.length - 1; i >= 0; i--) {
      const command = commands[i];
      if (command === undefined) continue;
      const flow = commandFlow(command, safeDestination);
      flows[i] = flow;
      safeDestination = flow.outputData && flow.inputData;
      if (i > 0 && directFilters) {
        const { words } = command;
        const filter = plainWord(words[0]);
        directFilters =
          DIRECT_FILTER.test(filter ?? "") &&
          flow.inputData &&
          words.every((word) => literalWord(word) !== undefined);
      }
    }

    let podPosition: CommandPolicy["podPosition"];
    if (unconditional && directFilters) {
      if (depth === 0) podPosition = "direct";
      else if (assignmentCapture) podPosition = "assignment";
    }

    for (let i = 0; i < commands.length; i++) {
      const command = commands[i];
      const flow = flows[i];
      if (command === undefined || flow === undefined) continue;
      const { words } = command;
      const allowAssignmentIdentity =
        depth === 0 &&
        unconditional &&
        commands.length === 1 &&
        flow.first === words.length &&
        command.group === undefined &&
        command.targets.length === 0 &&
        command.inputs.length === 0;
      const checkCommandRaw = opaqueInput || !flow.outputData || !flow.neverRuns;
      const assignmentBuiltin = /^(?:export|declare|local|readonly)$/.test(
        plainWord(words[flow.first]) ?? ""
      );
      let rawWords: Set<ShellWord> | undefined;
      let reportedExpansions: Set<ShellExpansion> | undefined;
      for (let j = 0; j < words.length; j++) {
        const word = words[j];
        if (word === undefined) continue;
        const data =
          !opaqueInput && flow.outputData && flow.dataArgsAfter !== -1 && j > flow.dataArgsAfter;
        let checkRaw =
          checkCommandRaw &&
          j >= flow.first &&
          (word.raw !== word.value || word.rawForMention !== undefined) &&
          !(assignmentBuiltin && SHELL_ASSIGNMENT.test(word.value));
        for (const expansion of activeShellExpansions(word)) {
          for (const verdict of expansionVerdicts(
            expansion,
            depth,
            data,
            flow.outputData,
            allowLogin,
            allowAssignmentIdentity
          )) {
            // The child supplied the evidence; do not match the spelling again.
            if (!verdict.own) {
              checkRaw = false;
              reportedExpansions ??= new Set();
              reportedExpansions.add(expansion);
            }
            yield verdict;
          }
        }
        if (checkRaw) {
          rawWords ??= new Set();
          rawWords.add(word);
        }
      }
      if (command.group !== undefined)
        yield* scriptVerdicts(command.group, depth + 1, {
          opaqueInput,
          outputData: flow.outputData,
          allowLogin,
        });

      let found = false;
      if (opaqueInput) {
        const mention = credentialMention(words, rawWords);
        if (mention !== undefined) {
          found = true;
          yield mention;
        }
      } else {
        for (const verdict of transcriptCommand(words, flow.first, {
          podPosition: i === 0 ? podPosition : undefined,
          loginPosition: allowLogin && (i !== 0 || directFilters),
          allowInert: flow.outputData,
          rawWords,
          depth,
          outputData: flow.outputData,
          reportedExpansions,
        })) {
          found = true;
          yield verdict;
        }
      }
      if (!found) {
        const split = splitString(words, flow.first);
        if (split !== undefined) {
          for (const child of scriptVerdicts(scanShell(split, depth + 1), depth + 1, {
            opaqueInput: true,
            outputData: false,
          })) {
            yield { own: false, description: child.description };
            break;
          }
        }
      }
      if (command.inputs.length > 0 || command.targets.length > 0)
        yield* inputVerdicts(command, flow, depth, opaqueInput, allowLogin);
    }
  }
}

export function scanCredentialInvocations(source: string): Iterable<ReadCredential> {
  return scriptVerdicts(scanShell(source), 0);
}
