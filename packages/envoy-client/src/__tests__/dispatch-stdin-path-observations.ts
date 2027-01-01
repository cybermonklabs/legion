import {
  collision,
  configUsage,
  conflict,
  type Diagnostic,
  diagnostic,
  isolatedDiagnostic,
  literal,
  type Observation,
  readFailure,
  refused,
  unexpected,
} from "./dispatch-stdin-path-diagnostics";
import {
  BAD_BYTES,
  besideValue,
  HELD,
  HELD_PATHS,
  type LivePair,
  parseWithFiles,
  STDIN_OPERANDS,
  STDIN_SPELLINGS,
} from "./dispatch-stdin-path-sets";

interface Binding {
  readonly name: string;
  readonly field: string;
  readonly value?: unknown;
  readonly append?: boolean;
  readonly invalidBytes?: boolean;
}

interface Effect {
  readonly binding?: Binding;
  readonly beforeClaim?: Diagnostic;
  readonly afterClaim?: Diagnostic;
  readonly late?: Diagnostic;
  readonly refusal?: Diagnostic;
  readonly read?: string;
  readonly reservation?: {
    readonly label: string;
    readonly beforeRead: boolean;
    readonly held?: string;
  };
  readonly bare?: { readonly operand: string; readonly flag: string };
  readonly help?: boolean;
  readonly dryRun?: boolean;
}

type Shape = "text" | "append" | "number" | "number-list" | "json" | "text-file" | "json-file";

type Flag =
  | {
      readonly arity: "value";
      readonly field: string;
      readonly shape: Shape;
      readonly example: unknown;
    }
  | { readonly arity: "none"; readonly effect: Effect }
  | { readonly arity: "unknown" | "retired"; readonly consumes: boolean; readonly effect: Effect };

interface FlagGroup {
  readonly effects: readonly Effect[];
  readonly leftover: readonly string[];
}

export interface ArgumentGroup {
  readonly tokens: readonly string[];
  readonly outside?: boolean;
}

const ordinary = "/fixture/ordinary";
const configFields = ["action", "setting", "value"] as const;
const searchWordsLabel = "the words before the first flag";

function substituted(value: unknown, from: string, to: string): unknown {
  if (typeof value === "string") return value.replaceAll(from, to);
  if (Array.isArray(value)) return value.map((part) => substituted(part, from, to));
  if (typeof value === "object" && value !== null) {
    return Object.fromEntries(
      Object.entries(value).map(([key, part]) => [key, substituted(part, from, to)])
    );
  }
  return value;
}

function compose(tool: string, effects: readonly Effect[]): Observation {
  const reads: string[] = [];
  const problems: Diagnostic[] = [];
  const late: Diagnostic[] = [];
  const args: Record<string, unknown> = {};
  const claims = new Map<string, Binding>();
  const firstRefusals = new Set<string>();
  let reader: Effect["reservation"];
  let invalid: Binding | undefined;
  let dryRun = false;
  let help = false;

  for (const effect of effects) {
    const { reservation, binding, refusal, bare } = effect;
    if (reservation?.beforeRead) {
      if (reader !== undefined) {
        problems.push(collision(reader.label, reservation.label, [reader.held, reservation.held]));
        continue;
      }
      reader = reservation;
    }
    if (effect.read !== undefined) reads.push(effect.read);
    if (effect.beforeClaim !== undefined) problems.push(effect.beforeClaim);
    if (effect.help) help = true;
    if (effect.dryRun) dryRun = true;
    if (bare) {
      const { flag, operand } = bare;
      const earlier = claims.get(flag.slice(2));
      if (earlier?.name.startsWith("--")) {
        problems.push(
          diagnostic("stray", [...new Set([earlier.name, flag])], operand, String(earlier.value))
        );
      } else {
        problems.push(diagnostic("stray", [flag], operand, "first argument"));
      }
    }
    const first = binding === undefined ? undefined : claims.get(binding.field);
    const conflictFound =
      binding !== undefined && first !== undefined && !(binding.append && first.append);
    if (binding?.invalidBytes) invalid ??= binding;
    if (binding && conflictFound && first) {
      problems.push(conflict(first.name, binding.name, binding.field));
    } else if (binding) {
      claims.set(binding.field, binding);
      if (binding.value !== undefined) {
        args[binding.field] = binding.append
          ? [
              ...((args[binding.field] as unknown[] | undefined) ?? []),
              ...(binding.value as unknown[]),
            ]
          : binding.value;
      }
      if (effect.late) late.push(effect.late);
    }
    if (effect.afterClaim && !(conflictFound && binding?.append)) problems.push(effect.afterClaim);
    if (reservation && !reservation.beforeRead && !conflictFound) {
      if (reader !== undefined) {
        problems.push(collision(reader.label, reservation.label, [reader.held, reservation.held]));
      } else reader = reservation;
    }
    if (refusal && !firstRefusals.has(refusal.flags[0] ?? refusal.names[0] ?? "")) {
      firstRefusals.add(refusal.flags[0] ?? refusal.names[0] ?? "");
      problems.push(refusal);
    }
  }
  if (help) return { parsed: { kind: "help", tool }, reads };
  if (problems.length || late.length) return refused(tool, [...problems, ...late], reads);
  if (invalid)
    return { parsed: { kind: "unstorable", tool, field: invalid.field, bytes: BAD_BYTES }, reads };
  return { parsed: { kind: "call", tool, args, dryRun }, reads };
}

export class Expectations {
  private readonly flags = new Map<string, Flag>();
  private readonly companions = new Map<string, Effect>();
  private readonly groups = new Map<string, FlagGroup>();
  private readonly bareWords = new Map<string, Effect>();
  private readonly searchWords = new Map<string, boolean>();
  private readonly twins = new Map<string, string>();

  constructor(
    private readonly tool: string,
    private readonly words: readonly string[],
    pairs: readonly LivePair[]
  ) {
    for (const pair of pairs) this.twins.set(pair.flag, pair.twin);
  }

  private isolated(tokens: readonly string[]) {
    const prefix = this.tool === "dispatch_config" ? ["list"] : [];
    return parseWithFiles([...this.words, ...prefix, ...tokens]);
  }

  private flag(name: string): Flag {
    const cached = this.flags.get(name);
    if (cached) return cached;
    const bare = this.isolated([name]);
    const { parsed } = bare;
    let model: Flag;
    if (parsed.kind === "help") model = { arity: "none", effect: { help: true } };
    else if (parsed.kind === "call") {
      const assignment = Object.entries(parsed.args).find(
        ([field]) => this.tool !== "dispatch_config" || field !== "action"
      );
      const binding = assignment && { name, field: assignment[0], value: assignment[1] };
      model = { arity: "none", effect: { binding, dryRun: parsed.dryRun } };
    } else if (parsed.kind === "refused" && parsed.problems.length === 1) {
      const problem = isolatedDiagnostic(parsed.problems[0] ?? "", name, undefined);
      if (problem.reason === "unknown" || problem.reason === "retired") {
        const withWord = this.isolated([name, "probe-word"]).parsed;
        model = {
          arity: problem.reason,
          consumes: withWord.kind === "refused" && withWord.problems.length === 1,
          effect: { beforeClaim: problem },
        };
      } else if (problem.reason === "missing") {
        model = this.valueFlag(name);
      } else {
        throw new Error(`${this.tool} ${name}: expected a bare flag or a value-taking flag`);
      }
    } else {
      throw new Error(`${this.tool} ${name}: invalid isolated result ${JSON.stringify(bare)}`);
    }
    this.flags.set(name, model);
    return model;
  }

  private valueFlag(name: string): Extract<Flag, { arity: "value" }> {
    const sample = this.isolated([name, ordinary]);
    const { parsed, reads } = sample;
    const claim = (result: typeof parsed) => {
      if (result.kind === "call") {
        const entries = Object.entries(result.args).filter(
          ([field]) => this.tool !== "dispatch_config" || field !== "action"
        );
        if (entries.length === 1 && entries[0]) return entries[0];
      }
      throw new Error(`${this.tool} ${name}: expected one field in ${JSON.stringify(result)}`);
    };
    if (parsed.kind === "call") {
      const [field, example] = claim(parsed);
      const shape = reads.length
        ? typeof example === "string"
          ? "text-file"
          : "json-file"
        : Array.isArray(example)
          ? "append"
          : "text";
      return { arity: "value", field, shape, example };
    }
    if (parsed.kind === "refused" && parsed.problems.length === 1) {
      const { reason } = isolatedDiagnostic(parsed.problems[0] ?? "", name, ordinary);
      if (reason === "json" || reason === "number") {
        const [field, example] = claim(
          this.isolated([name, reason === "json" ? "{}" : "1"]).parsed
        );
        const shape =
          reason === "json" ? "json" : Array.isArray(example) ? "number-list" : "number";
        return { arity: "value", field, shape, example };
      }
    }
    throw new Error(`${this.tool} ${name}: unexpected value probe ${JSON.stringify(sample)}`);
  }

  private valueEffect(
    name: string,
    model: Extract<Flag, { arity: "value" }>,
    operand: string,
    outside: boolean
  ): Effect {
    const { field, shape, example } = model;
    const append = shape === "append" || shape === "number-list";
    const binding = { name, field, append };
    const builtinStdin = STDIN_OPERANDS.includes(operand);
    const alias = STDIN_SPELLINGS.some((path) => path === operand);
    const upload = name === "--image" || (this.tool === "dispatch_artifact" && name === "--path");
    const twin = this.twins.get(name);

    if (shape === "text-file" || shape === "json-file") {
      const read = operand;
      const reservation = builtinStdin
        ? { label: `${name} ${operand}`, beforeRead: true }
        : undefined;
      if (operand === "/fails")
        return { read, reservation, beforeClaim: readFailure(name, operand) };
      if (operand === "/not-utf8")
        return { read, reservation, binding: { ...binding, invalidBytes: true } };
      const held = HELD_PATHS.get(operand);
      if (shape === "json-file" && held !== undefined)
        return { read, reservation, beforeClaim: diagnostic("json", [name]) };
      const value: unknown = shape === "json-file" ? { quote: " held " } : (held ?? HELD);
      return {
        read,
        reservation:
          this.tool === "dispatch_artifact" && name === "--path-file" && held !== undefined
            ? { label: `${name} ${operand}`, beforeRead: false, held }
            : reservation,
        binding: { ...binding, value },
      };
    }
    if (shape === "text") {
      const refusal =
        (builtinStdin && twin !== undefined) || (operand === "-" && !upload)
          ? literal(name, operand, twin)
          : undefined;
      const reservation =
        upload && alias ? { label: `${name} ${operand}`, beforeRead: false } : undefined;
      if (
        refusal ||
        reservation ||
        outside ||
        (operand !== "" && operand !== " " && operand !== "./")
      ) {
        return { binding: { ...binding, value: operand }, refusal, reservation };
      }
    }
    if (outside) {
      if (shape === "json") {
        if (!operand.startsWith('"')) return { beforeClaim: diagnostic("json", [name]) };
        return { binding: { ...binding, value: JSON.parse(operand) } };
      }
      if (shape === "number" || shape === "number-list") {
        return { binding, afterClaim: diagnostic("number", [name], operand) };
      }
      return {
        binding: { ...binding, value: substituted(example, ordinary, operand) },
        reservation:
          upload && alias ? { label: `${name} ${operand}`, beforeRead: false } : undefined,
      };
    }
    if (shape === "append" && upload) {
      return {
        binding: { ...binding, value: [operand] },
        reservation: alias ? { label: `${name} ${operand}`, beforeRead: false } : undefined,
      };
    }
    const key = JSON.stringify([name, operand]);
    const cached = this.companions.get(key);
    if (cached) return cached;
    const { parsed } = this.isolated([`${name}=${operand}`]);
    let effect: Effect;
    if (parsed.kind === "call") effect = { binding: { ...binding, value: parsed.args[field] } };
    else if (parsed.kind === "refused" && parsed.problems.length === 1) {
      const problem = isolatedDiagnostic(parsed.problems[0] ?? "", name, operand);
      if (problem.reason === "identifier")
        effect = { binding: { ...binding, value: operand }, late: problem };
      else if (problem.reason === "json") effect = { beforeClaim: problem };
      else effect = { binding, afterClaim: problem };
    } else
      throw new Error(`${this.tool} ${key}: unexpected companion result ${JSON.stringify(parsed)}`);
    this.companions.set(key, effect);
    return effect;
  }

  private flagGroup(tokens: readonly string[], outside = false): FlagGroup {
    const key = JSON.stringify([tokens, outside]);
    let group = this.groups.get(key);
    if (!group) {
      group = this.describeFlagGroup(tokens, outside);
      this.groups.set(key, group);
    }
    return group;
  }

  private describeFlagGroup(tokens: readonly string[], outside: boolean): FlagGroup {
    const { flag: name, value } = besideValue(tokens);
    if (name === undefined) throw new Error("empty flag group");
    const model = this.flag(name);
    const inline = tokens[0]?.includes("=") ?? false;
    if (model.arity === "none") {
      return inline
        ? { effects: [{ beforeClaim: diagnostic("noValue", [name]) }], leftover: [] }
        : { effects: [model.effect], leftover: tokens.slice(1) };
    }
    if (model.arity !== "value") {
      return { effects: [model.effect], leftover: model.consumes || inline ? [] : tokens.slice(1) };
    }
    return {
      effects: [
        value === undefined
          ? { beforeClaim: diagnostic("missing", [name]) }
          : this.valueEffect(name, model, value, outside),
      ],
      leftover: [],
    };
  }

  private word(word: string, first: boolean, outside: boolean): Effect {
    if (outside) return { beforeClaim: unexpected(word) };
    let cached = this.bareWords.get(word);
    if (!cached) {
      const { parsed } = this.isolated([word]);
      const binding = parsed.kind === "call" ? Object.entries(parsed.args)[0] : undefined;
      if (binding) {
        const [field] = binding;
        const noun = field === "issue" ? "issue key" : "reference";
        cached = { binding: { name: `the ${noun} ${word}`, field, value: word } };
      } else cached = { beforeClaim: unexpected(word) };
      this.bareWords.set(word, cached);
    }
    const { binding } = cached;
    return first || !binding ? cached : { bare: { operand: word, flag: `--${binding.field}` } };
  }

  private startsSearchFlag(word: string): boolean {
    if (word.startsWith("--")) return true;
    if (!word.startsWith("-")) return false;
    let cached = this.searchWords.get(word);
    if (cached === undefined) {
      const { parsed } = this.isolated([word]);
      cached = !(parsed.kind === "call" && parsed.args.query === word);
      this.searchWords.set(word, cached);
    }
    return cached;
  }

  private config(groups: readonly ArgumentGroup[], prefix: readonly string[]): Observation {
    const effects: Effect[] = [];
    let slot = 0;
    let sawFlag = false;
    let usage = false;
    const addUsage = () => {
      if (!usage) effects.push({ beforeClaim: configUsage });
      usage = true;
    };
    const addWords = (words: readonly string[]) => {
      for (const operand of words) {
        const field = configFields[slot];
        if (sawFlag || field === undefined) addUsage();
        else if (operand === "-")
          effects.push({ refusal: literal(`<${field}>`, operand, undefined) });
        else {
          effects.push({ binding: { name: `<${field}>`, field, value: operand } });
          slot++;
        }
      }
    };
    addWords(prefix);
    for (const group of groups) {
      const first = group.tokens[0];
      if (first?.startsWith("--")) {
        if (slot === 0 && first !== "--help") addUsage();
        sawFlag = true;
        const { effects: next, leftover } = this.flagGroup(group.tokens, group.outside);
        effects.push(...next);
        addWords(leftover);
      } else addWords(group.tokens);
    }
    return compose(this.tool, effects);
  }

  private query(words: readonly string[]): Effect {
    const value = words.join(" ");
    return {
      binding: { name: searchWordsLabel, field: "query", value },
      refusal: STDIN_SPELLINGS.some((path) => path === value)
        ? literal("--query", value, "--query-file")
        : undefined,
    };
  }

  fileField(name: string): string {
    const model = this.flag(name);
    if (model.arity !== "value" || (model.shape !== "text-file" && model.shape !== "json-file")) {
      throw new Error(`${this.tool} ${name} does not read a file`);
    }
    return model.field;
  }

  observe(given: readonly ArgumentGroup[], prefix: readonly string[] = []): Observation {
    let groups = given.filter(({ tokens }) => tokens.length);
    const [firstGroup, secondGroup] = groups;
    const firstWord = firstGroup?.tokens[0];
    const secondWord = secondGroup?.tokens[0];
    if (
      firstWord?.startsWith("--") &&
      !firstWord.includes("=") &&
      firstGroup?.tokens.length === 1 &&
      secondWord !== undefined &&
      !secondWord.startsWith("--")
    ) {
      const model = this.flag(firstWord);
      if (model.arity === "value" || (model.arity !== "none" && model.consumes)) {
        groups = [
          { tokens: [firstWord, secondWord], outside: secondGroup?.outside },
          { tokens: secondGroup?.tokens.slice(1) ?? [], outside: secondGroup?.outside },
          ...groups.slice(2),
        ];
      }
    }
    if (this.tool === "dispatch_config") return this.config(groups, prefix);
    const effects: Effect[] = [];
    const search = this.tool === "dispatch_search";
    const leading = [...prefix];
    let inLeading = search;
    let afterLeading = false;
    for (const group of groups) {
      const first = group.tokens[0];
      if (first === undefined) continue;
      if (inLeading && !this.startsSearchFlag(first)) {
        leading.push(...group.tokens);
        continue;
      }
      if (inLeading) {
        inLeading = false;
        if (leading.length) {
          effects.push(this.query(leading));
          afterLeading = true;
        }
      }
      if (first.startsWith("--")) {
        const { effects: next, leftover } = this.flagGroup(group.tokens, group.outside);
        effects.push(...next);
        for (const word of leftover) effects.push(this.word(word, false, group.outside === true));
      } else {
        for (const word of group.tokens) {
          const shorthand = `-${word.split("=", 1)[0]}`;
          if (afterLeading && word.startsWith("-") && this.flag(shorthand).arity !== "unknown") {
            effects.push({
              beforeClaim: diagnostic("stray", [shorthand, "--query"], word, leading.join(" ")),
            });
          } else if (search) effects.push({ beforeClaim: unexpected(word) });
          else effects.push(this.word(word, effects.length === 0, group.outside === true));
          afterLeading = false;
        }
      }
      afterLeading = false;
    }
    if (inLeading && leading.length) effects.push(this.query(leading));
    return compose(this.tool, effects);
  }
}
