import {
  badIdentifier,
  bareField,
  type CompanionFlag,
  companionFlag,
  jsonOperands,
  mentionOperands,
  numberOperands,
  optionOperands,
} from "./dispatch-stdin-path-companions";
import {
  collision,
  configUsage,
  conflict,
  type Diagnostic,
  diagnostic,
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

type ValueFlag = Extract<CompanionFlag, { arity: "value" }>;
type Flag =
  | ValueFlag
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

const configFields = ["action", "setting", "value"] as const;
const retiredFlags = {
  "--blocked-by": true,
  "--clear-blocked-by": false,
  "--include-parent": false,
  "--no-include-parent": false,
};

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
          diagnostic(
            "stray",
            earlier.name === flag ? [flag] : [earlier.name, flag],
            operand,
            String(earlier.value)
          )
        );
      } else {
        problems.push(diagnostic("stray", [flag, flag], operand, operand));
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
    if (refusal?.literal && !firstRefusals.has(refusal.literal.subject)) {
      firstRefusals.add(refusal.literal.subject);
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
  private readonly groups = new Map<string, FlagGroup>();
  private readonly twins = new Map<string, string>();
  private readonly fileTwins = new Map<string, string>();

  constructor(
    private readonly tool: string,
    pairs: readonly LivePair[]
  ) {
    for (const pair of pairs) {
      this.twins.set(pair.flag, pair.twin);
      this.fileTwins.set(pair.twin, pair.flag);
    }
  }

  private flag(name: string): Flag {
    const cached = this.flags.get(name);
    if (cached) return cached;
    const inlineTwin = this.fileTwins.get(name);
    const declared = companionFlag(this.tool, name);
    let model: Flag;
    if (declared?.arity === "value") model = declared;
    else if (inlineTwin !== undefined) {
      model = {
        arity: "value",
        field: inlineTwin.slice(2).replaceAll("-", "_"),
        shape: "text-file",
      };
    } else if (this.twins.has(name)) {
      model = { arity: "value", field: name.slice(2).replaceAll("-", "_"), shape: "text" };
    } else if (declared?.arity === "switch") {
      model = {
        arity: "none",
        effect: { binding: { name, field: declared.field, value: declared.value } },
      };
    } else if (declared !== undefined) {
      model = {
        arity: "none",
        effect: declared.arity === "help" ? { help: true } : { dryRun: true },
      };
    } else if (this.tool === "dispatch_issue_update" && Object.hasOwn(retiredFlags, name)) {
      const consumes = retiredFlags[name as keyof typeof retiredFlags];
      const blocker = name === "--blocked-by" || name === "--clear-blocked-by";
      model = {
        arity: "retired",
        consumes,
        effect: {
          beforeClaim: blocker
            ? diagnostic(
                "retired",
                [name, "--issue", "--blocked-by", "--issue", "--blocked-by"],
                "<KEY>",
                "<KEY>",
                "<KEY>",
                "<KEY>"
              )
            : diagnostic("retired", [name]),
        },
      };
    } else {
      model = {
        arity: "unknown",
        consumes: true,
        effect: { beforeClaim: diagnostic("unknown", [name]) },
      };
    }
    this.flags.set(name, model);
    return model;
  }

  hasDeclaredFlag(name: string): boolean {
    const { arity } = this.flag(name);
    return arity === "value" || arity === "none";
  }

  private valueEffect(name: string, model: ValueFlag, operand: string): Effect {
    const { field, shape } = model;
    const append =
      shape === "list" ||
      shape === "option" ||
      shape === "number-list" ||
      shape === "mention-role" ||
      shape === "mention-person";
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
        return { read, reservation, beforeClaim: diagnostic("json", [name], "/") };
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
      const late = badIdentifier(this.tool, field, operand)
        ? diagnostic("identifier", [name], ...(operand === "./" ? ["./"] : []))
        : undefined;
      return { binding: { ...binding, value: operand }, refusal, reservation, late };
    }
    if (shape === "json") {
      if (Object.hasOwn(jsonOperands, operand)) {
        return { binding: { ...binding, value: jsonOperands[operand] } };
      }
      const token = alias ? "/" : operand === "plainword" ? "plainword" : undefined;
      return { beforeClaim: diagnostic("json", [name], ...(token === undefined ? [] : [token])) };
    }
    if (shape === "number" || shape === "number-list") {
      if (shape === "number-list" && (operand === "none" || operand === "null")) {
        return { binding: { ...binding, value: [null] } };
      }
      const value = numberOperands[operand];
      return value === undefined
        ? { binding, afterClaim: diagnostic("number", [name], operand) }
        : { binding: { ...binding, value: append ? [value] : value } };
    }
    if (shape === "option") {
      const option = optionOperands[operand];
      if (!option && (operand === "person:x" || operand === "./" || operand.includes(": "))) {
        throw new Error(
          `Missing companion expectation for ${this.tool} ${name} ${JSON.stringify(operand)}`
        );
      }
      return { binding: { ...binding, value: [option ?? { label: operand }] } };
    }
    if (shape === "mention-role" || shape === "mention-person") {
      const prefix = shape === "mention-role" ? "role:" : "person:";
      if (operand === "" || operand === " ")
        return { binding, afterClaim: diagnostic("prefix", [name]) };
      if (operand.startsWith(prefix)) {
        return {
          binding,
          afterClaim: diagnostic(
            "prefix",
            [name, name, name, "--mention"],
            operand,
            `${prefix}${operand}`,
            operand.slice(prefix.length),
            operand
          ),
        };
      }
      return { binding: { ...binding, value: [`${prefix}${operand}`] } };
    }
    const mention = name === "--mention" ? mentionOperands[operand] : undefined;
    if (name === "--mention" && (operand === "person:x" || operand === "role:x") && !mention) {
      throw new Error(
        `Missing companion expectation for ${this.tool} ${name} ${JSON.stringify(operand)}`
      );
    }
    return {
      binding: { ...binding, value: [mention ?? operand] },
      reservation: upload && alias ? { label: `${name} ${operand}`, beforeRead: false } : undefined,
    };
  }

  private flagGroup(tokens: readonly string[]): FlagGroup {
    const key = JSON.stringify(tokens);
    let group = this.groups.get(key);
    if (!group) {
      group = this.describeFlagGroup(tokens);
      this.groups.set(key, group);
    }
    return group;
  }

  private describeFlagGroup(tokens: readonly string[]): FlagGroup {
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
          : this.valueEffect(name, model, value),
      ],
      leftover: [],
    };
  }

  private word(word: string, first: boolean, outside: boolean): Effect {
    if (outside) return { beforeClaim: unexpected(word) };
    const field = bareField(this.tool, word);
    if (field === undefined) return { beforeClaim: unexpected(word) };
    return first
      ? { binding: { name: word, field, value: word } }
      : { bare: { operand: word, flag: `--${field}` } };
  }

  private startsSearchFlag(word: string): boolean {
    return (
      word.startsWith("--") ||
      /^-[a-z]?$/i.test(word) ||
      ["-dry-run", "-limit", "-project"].includes(word.split("=", 1)[0] ?? "")
    );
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
        const { effects: next, leftover } = this.flagGroup(group.tokens);
        effects.push(...next);
        addWords(leftover);
      } else addWords(group.tokens);
    }
    return compose(this.tool, effects);
  }

  private query(words: readonly string[]): Effect {
    const value = words.join(" ");
    return {
      binding: { name: "", field: "query", value },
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
        const { effects: next, leftover } = this.flagGroup(group.tokens);
        effects.push(...next);
        for (const word of leftover) effects.push(this.word(word, false, group.outside === true));
      } else {
        for (const word of group.tokens) {
          const shorthand = `-${word.split("=", 1)[0]}`;
          if (afterLeading && word.startsWith("-") && this.flag(shorthand).arity !== "unknown") {
            effects.push({
              beforeClaim: diagnostic(
                "stray",
                [shorthand, "--query"],
                word,
                [...leading, word].join(" ")
              ),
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
