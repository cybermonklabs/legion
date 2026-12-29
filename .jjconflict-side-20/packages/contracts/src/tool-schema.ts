import type { z } from "zod";

export type SchemaLiteral = string | number | boolean | null;

export interface SchemaNode<E> {
  optional(): E;
  nullable(): E;
  describe(text: string): E;
}

export interface SchemaApi<E extends SchemaNode<E>> {
  string(opts?: { min?: number; max?: number; maxHint?: string }): E;
  number(opts?: { int?: boolean; min?: number; max?: number }): E;
  boolean(): E;
  enum(values: readonly [string, ...string[]]): E;
  literal(values: readonly [SchemaLiteral, ...SchemaLiteral[]]): E;
  array(item: E, opts?: { min?: number; max?: number }): E;
  unknown(): E;
  object(shape: Record<string, E>, opts?: { strict?: boolean }): E;
  refineObject(
    shape: Record<string, E>,
    check: (value: unknown) => boolean,
    message: string | ((value: unknown) => string),
    opts?: { strict?: boolean }
  ): E;
}

export type ToolArgumentsShape = Readonly<Record<string, unknown>>;

interface ZodErrorParams {
  error(issue: { input: unknown }): string;
}

type ZodNode = z.ZodType & {
  min(value: number): ZodNode;
  max(value: number, params?: ZodErrorParams): ZodNode;
  int(): ZodNode;
};

export function overCapMessage(length: number, max: number): string {
  return `is ${length - max} characters over the ${max}-character limit (${length}/${max})`;
}

interface ZodObjectNode {
  refine(check: (value: unknown) => unknown, params?: string | ZodErrorParams): ZodNode;
  strict(): ZodObjectNode;
}

interface ZodApi {
  string(): ZodNode;
  number(): ZodNode;
  boolean(): ZodNode;
  enum(values: readonly [string, ...string[]]): ZodNode;
  literal?(values: readonly SchemaLiteral[]): ZodNode;
  array(item: ZodNode): ZodNode;
  unknown(): ZodNode;
  object(shape: Record<string, ZodNode>): ZodObjectNode;
}

export type ZodBuilderName = keyof ZodApi;

function literalOfSet(api: ZodApi, values: readonly SchemaLiteral[]): ZodNode | undefined {
  const node = api.literal?.(values);
  if (node === undefined || typeof node.safeParse !== "function") return undefined;
  return values.every((value) => node.safeParse(value).success) ? node : undefined;
}

export function zodSchemaApi(zod: unknown): SchemaApi<z.ZodType> {
  const api = zod as ZodApi;

  return {
    string: (opts = {}) => {
      let schema = api.string();
      if (opts.min !== undefined) schema = schema.min(opts.min);
      if (opts.max !== undefined) {
        const max = opts.max;
        const hint = opts.maxHint === undefined ? "" : `; ${opts.maxHint}`;
        schema = schema.max(max, {
          error: (issue) =>
            overCapMessage(typeof issue.input === "string" ? issue.input.length : max + 1, max) +
            hint,
        });
      }
      return schema;
    },
    number: (opts = {}) => {
      let schema = api.number();
      if (opts.int) schema = schema.int();
      if (opts.min !== undefined) schema = schema.min(opts.min);
      if (opts.max !== undefined) schema = schema.max(opts.max);
      return schema;
    },
    boolean: () => api.boolean(),
    enum: (values) => api.enum(values),
    literal: (values) => literalOfSet(api, values) ?? api.unknown(),
    unknown: () => api.unknown(),
    array: (item, opts = {}) => {
      let schema = api.array(item as ZodNode);
      if (opts.min !== undefined) schema = schema.min(opts.min);
      if (opts.max !== undefined) schema = schema.max(opts.max);
      return schema;
    },
    object: (shape, opts = {}) => {
      let schema = api.object(shape as unknown as Record<string, ZodNode>);
      if (opts.strict) schema = schema.strict();
      return schema as unknown as z.ZodType;
    },
    refineObject: (shape, check, message, opts = {}) => {
      let schema = api.object(shape as unknown as Record<string, ZodNode>);
      if (opts.strict) schema = schema.strict();
      return schema.refine(
        check,
        typeof message === "string" ? message : { error: (issue) => message(issue.input) }
      ) as z.ZodType;
    },
  };
}
