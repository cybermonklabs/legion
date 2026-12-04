/** Typed answer builders and the branded `StubAnswer` union (plan D3).
 *
 *  `stubAnswerBrand` is private to this module, so a plain object literal written by hand in a
 *  spec file or helper is neither compile-time assignable to `StubAnswer` nor accepted by
 *  `isStubAnswer` at runtime. */
import type { LiveServerFrame, LiveView } from "@legion/contracts/dispatch-api";

import type { AnswerBody, AnswerMethodsOf, AnswerRoute, HttpMethod } from "./contract";
import { type CheckTextTrees, type DeepReadonly, normalizeTextTrees } from "./trees";

const stubAnswerBrand: unique symbol = Symbol("StubAnswer");

interface StubHttpAnswerBase<
  R extends AnswerRoute = AnswerRoute,
  M extends HttpMethod = HttpMethod,
  S extends number = number,
> {
  readonly [stubAnswerBrand]: true;
  readonly kind: "http";
  readonly builder: string;
  readonly route: R;
  readonly method: M;
  readonly status: S;
}

export interface StubJsonAnswer<
  R extends AnswerRoute = AnswerRoute,
  M extends HttpMethod = HttpMethod,
  S extends number = number,
  Body = unknown,
> extends StubHttpAnswerBase<R, M, S> {
  readonly format: "json";
  readonly body: Body;
}

export interface StubBytesAnswer<
  R extends AnswerRoute = AnswerRoute,
  M extends HttpMethod = HttpMethod,
  S extends number = number,
> extends StubHttpAnswerBase<R, M, S> {
  readonly format: "bytes";
  readonly contentType: string;
  readonly base64: string;
  readonly bytes: Uint8Array;
}

export interface StubEmptyAnswer<
  R extends AnswerRoute = AnswerRoute,
  M extends HttpMethod = HttpMethod,
  S extends number = 204,
> extends StubHttpAnswerBase<R, M, S> {
  readonly format: "empty";
  readonly body?: undefined;
}

export type StubHttpAnswer<
  R extends AnswerRoute = AnswerRoute,
  M extends HttpMethod = HttpMethod,
  S extends number = number,
  Body = unknown,
> = StubJsonAnswer<R, M, S, Body> | StubBytesAnswer<R, M, S> | StubEmptyAnswer<R, M, S>;

export interface StubLiveAnswer {
  readonly [stubAnswerBrand]: true;
  readonly kind: "live";
  readonly builder: string;
  readonly view: LiveView["kind"];
  readonly frames: readonly LiveServerFrame[];
}

export interface StubDocAnswer {
  readonly [stubAnswerBrand]: true;
  readonly kind: "doc";
  readonly builder: string;
  readonly artifactId: string;
  readonly markdown: string;
  readonly blockIds: readonly string[];
  readonly scope: "read-write" | "readonly";
}

export type StubAnswer = StubHttpAnswer | StubLiveAnswer | StubDocAnswer;

/** Overrides accepted by a JSON builder: shallow `Partial` for objects, whole replacement for
 *  arrays, `Partial<NonNullable<Body>> | null` for nullable objects, and `undefined` for 204. */
export type AnswerOverrides<Body> = [Body] extends [undefined]
  ? undefined
  : [Body] extends [readonly unknown[]]
    ? Body
    : null extends Body
      ? Partial<NonNullable<Body>> | null
      : Body extends object
        ? Partial<Body>
        : Body;

export type AnswerBuilder<
  R extends AnswerRoute,
  M extends AnswerMethodsOf<R>,
  S extends number,
> = S extends 204
  ? () => StubEmptyAnswer<R, M, 204>
  : (
      overrides?: AnswerOverrides<AnswerBody<R, M, S>>
    ) => StubJsonAnswer<R, M, S, AnswerBody<R, M, S>>;

export type TextAnswerBuilder<
  R extends AnswerRoute,
  M extends AnswerMethodsOf<R>,
  S extends number,
> = S extends 204
  ? () => StubEmptyAnswer<R, M, 204>
  : <const O extends DeepReadonly<AnswerOverrides<AnswerBody<R, M, S>>> = never>(
      overrides?: [O] extends [never]
        ? undefined
        : O & CheckTextTrees<NonNullable<AnswerBody<R, M, S>>, O>
    ) => StubJsonAnswer<R, M, S, AnswerBody<R, M, S>>;
export interface BuilderRouteSpec<
  R extends AnswerRoute,
  M extends AnswerMethodsOf<R>,
  S extends number,
> {
  /** Human-readable builder name printed by `e2e:stub:inventory`. Defaults to `<METHOD> <route> <status>`. */
  readonly name?: string;
  readonly route: R;
  readonly method: M;
  readonly status: S;
}

function defaultBuilderName(method: string, route: string, status: number): string {
  return `${method} ${route} ${status}`;
}

function mergeBody<Body>(defaults: Body, overrides: AnswerOverrides<Body> | undefined): Body {
  if (overrides === undefined) return defaults;
  if (
    overrides === null ||
    defaults === null ||
    typeof defaults !== "object" ||
    typeof overrides !== "object" ||
    Array.isArray(defaults) ||
    Array.isArray(overrides)
  ) {
    return overrides as Body;
  }
  const merged: Record<string, unknown> = { ...(defaults as Record<string, unknown>) };
  for (const [key, value] of Object.entries(overrides as Record<string, unknown>)) {
    if (value === undefined) {
      delete merged[key];
    } else {
      merged[key] = value;
    }
  }
  return normalizeTextTrees(merged as Body, overrides);
}
function decodeBase64(base64: string): Uint8Array {
  const binary = atob(base64);
  const bytes = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i += 1) {
    bytes[i] = binary.charCodeAt(i);
  }
  return bytes;
}

/** Defines a typed HTTP JSON (or 204 empty) builder checked against the contract type for
 *  `{ route, method, status }`. */
export function defineBuilder<
  const R extends AnswerRoute,
  const M extends AnswerMethodsOf<R>,
  const S extends number,
>(spec: BuilderRouteSpec<R, M, S>, defaults: NoInfer<AnswerBody<R, M, S>>): AnswerBuilder<R, M, S> {
  const builder = spec.name ?? defaultBuilderName(spec.method, spec.route, spec.status);
  if (spec.status === 204) {
    const emptyFn = (): StubEmptyAnswer<R, M, 204> => ({
      [stubAnswerBrand]: true,
      kind: "http",
      format: "empty",
      builder,
      route: spec.route,
      method: spec.method,
      status: 204,
    });
    return emptyFn as AnswerBuilder<R, M, S>;
  }
  const jsonFn = (
    overrides?: AnswerOverrides<AnswerBody<R, M, S>>
  ): StubJsonAnswer<R, M, S, AnswerBody<R, M, S>> => ({
    [stubAnswerBrand]: true,
    kind: "http",
    format: "json",
    builder,
    route: spec.route,
    method: spec.method,
    status: spec.status,
    body: mergeBody(defaults, overrides),
  });
  return jsonFn as AnswerBuilder<R, M, S>;
}

/** Defines a typed text-bearing HTTP JSON builder whose type enforces Go's display-tree rule
 *  (plan D10): every non-empty text field must carry a `NonEmptyDisplayTree` beside it, and every
 *  empty text field must omit its tree, on both defaults and overrides. */
export function defineTextBuilder<
  const R extends AnswerRoute,
  const M extends AnswerMethodsOf<R>,
  const S extends number,
  const D extends NoInfer<DeepReadonly<AnswerBody<R, M, S>>>,
>(
  spec: BuilderRouteSpec<R, M, S>,
  defaults: D & CheckTextTrees<NonNullable<AnswerBody<R, M, S>>, D>
): TextAnswerBuilder<R, M, S> {
  return defineBuilder(
    spec,
    defaults as unknown as NoInfer<AnswerBody<R, M, S>>
  ) as unknown as TextAnswerBuilder<R, M, S>;
}
export interface BytesPayload {
  readonly contentType: string;
  readonly base64: string;
}

/** Defines a typed binary HTTP answer builder (such as `ONE_PIXEL_PNG` on an artifact version
 *  download). */
export function defineBytesBuilder<
  const R extends AnswerRoute,
  const M extends AnswerMethodsOf<R>,
  const S extends number,
>(
  spec: BuilderRouteSpec<R, M, S>,
  defaults: BytesPayload
): (overrides?: Partial<BytesPayload>) => StubBytesAnswer<R, M, S> {
  const builder = spec.name ?? defaultBuilderName(spec.method, spec.route, spec.status);
  return (overrides) => {
    const contentType = overrides?.contentType ?? defaults.contentType;
    const base64 = overrides?.base64 ?? defaults.base64;
    return {
      [stubAnswerBrand]: true,
      kind: "http",
      format: "bytes",
      builder,
      route: spec.route,
      method: spec.method,
      status: spec.status,
      contentType,
      base64,
      bytes: decodeBase64(base64),
    };
  };
}

/** Defines a typed `/ws/live` answer builder for one `LiveView` kind. */
export function defineLiveBuilder<const V extends LiveView["kind"]>(
  spec: { readonly name?: string; readonly view: V },
  defaults: readonly LiveServerFrame[]
): (frames?: readonly LiveServerFrame[]) => StubLiveAnswer {
  const builder = spec.name ?? `live:${spec.view}`;
  return (frames) => ({
    [stubAnswerBrand]: true,
    kind: "live",
    builder,
    view: spec.view,
    frames: frames ?? defaults,
  });
}

export interface DocPayload {
  readonly artifactId: string;
  readonly markdown: string;
  readonly blockIds: readonly string[];
  readonly scope?: "read-write" | "readonly";
}

/** Defines a typed `/ws/doc/{artifact}` answer builder. */
export function defineDocBuilder(
  spec: { readonly name?: string },
  defaults: DocPayload
): (overrides?: Partial<DocPayload>) => StubDocAnswer {
  const builder = spec.name ?? "doc";
  return (overrides) => ({
    [stubAnswerBrand]: true,
    kind: "doc",
    builder,
    artifactId: overrides?.artifactId ?? defaults.artifactId,
    markdown: overrides?.markdown ?? defaults.markdown,
    blockIds: overrides?.blockIds ?? defaults.blockIds,
    scope: overrides?.scope ?? defaults.scope ?? "read-write",
  });
}
/** Runtime check that `value` was produced by a builder in `answer.ts`. */
export function isStubAnswer(value: unknown): value is StubAnswer {
  return typeof value === "object" && value !== null && stubAnswerBrand in value;
}
