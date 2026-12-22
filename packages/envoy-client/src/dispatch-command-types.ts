import type { DispatchToolSpec } from "@legion/contracts";

export type ScalarArray = "string" | "number" | "number-or-null";
export type Kind =
  | "string"
  | "number"
  | "boolean"
  | "options"
  | "json"
  | { readonly array: ScalarArray };

export interface FieldInfo {
  readonly kind: Kind;
  readonly required: boolean;
  readonly description?: string;
  readonly values?: readonly string[];
  /** The keys a JSON value of this field takes, as help lines (`shapeLines`); empty for none. */
  readonly shape: readonly string[];
  /**
   * What `--clear-<field>` sends, a value the field's schema admits: null for a nullable field,
   * else an empty list for a list or `options` field whose schema has no `minItems` above 0.
   * Absent where the schema admits neither, and then the field has no clear flag: a list that
   * must hold an item (`dispatch issue blocker add --blocked-by`) refuses every value one could
   * send.
   */
  readonly clears?: "null" | "empty list";
}

export type FlagAction =
  | "set"
  | "file"
  | "json"
  | "json-file"
  | "append"
  | "clear"
  | "true"
  | "false"
  | "help"
  | "dry-run";

export interface FlagEntry {
  readonly field?: string;
  readonly action: FlagAction;
  readonly value?: string;
  readonly text: string;
  /** A `PREFIXED_FLAGS` flag's prefix, and what an empty value fails to name. */
  readonly prefix?: { readonly text: string; readonly names: string };
}

/** A command that takes some fields as positional words, in `fields` order, before any flag. */
export interface PositionalSurface {
  readonly fields: readonly string[];
  /** Text flags taken only as written: no `-file` flag, and `-` is refused rather than sent. */
  readonly literalFlags: readonly string[];
  /** The help's usage lines, in place of `Usage: dispatch <command> [flags]`. */
  readonly usage: readonly string[];
  /** The one refusal of a positional word out of place: after a flag, or past `fields`. */
  readonly refusal: string;
  /** The help's line between the description and the arguments. */
  readonly introduction: string;
}

/** A spec command's surface: its spec, its command words, its fields and its flags. */
export interface CommandSurface {
  readonly spec: DispatchToolSpec;
  readonly command: string;
  readonly fields: ReadonlyMap<string, FieldInfo>;
  readonly flags: ReadonlyMap<string, FlagEntry>;
  readonly positional?: PositionalSurface;
}
