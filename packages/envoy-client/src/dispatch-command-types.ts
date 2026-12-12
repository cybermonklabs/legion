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
  readonly nullable: boolean;
  readonly required: boolean;
  readonly description?: string;
  readonly values?: readonly string[];
  /** The keys a JSON value of this field takes, as help lines (`shapeLines`); empty for none. */
  readonly shape: readonly string[];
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

export interface PositionalSurface {
  readonly fields: readonly string[];
  readonly literalFlags: readonly string[];
  readonly usage: readonly string[];
  readonly refusal: string;
  readonly introduction: string;
}

export interface CommandSurface {
  readonly spec: DispatchToolSpec;
  readonly command: string;
  readonly fields: ReadonlyMap<string, FieldInfo>;
  readonly flags: ReadonlyMap<string, FlagEntry>;
  readonly positional?: PositionalSurface;
}
