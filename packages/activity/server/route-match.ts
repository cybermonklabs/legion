/** A route row as a table finds it: a method and a path whose `{name}` segments are parameters. */
type RouteEntry<T> = { method: string; path: string; value: T };
type RouteMatch<T> = { value: T; params: Readonly<Record<string, string>> };

type Segment = { literal: string } | { parameter: string };
type Template<T> = { method: string; segments: readonly Segment[]; value: T };

const parameterSegment = /^\{([A-Za-z_][A-Za-z0-9_]*)\}$/;

function segmentsOf(method: string, path: string): Segment[] {
  const names = new Set<string>();
  return path.split("/").map((segment) => {
    const name = parameterSegment.exec(segment)?.[1];
    if (name === undefined) {
      if (segment.includes("{") || segment.includes("}"))
        throw new Error(`Invalid or duplicate activity route: ${method} ${path}`);
      return { literal: segment };
    }
    // The values are written into a plain object, where `__proto__` is no member and each other
    // name of `Object.prototype` would hide a method the object inherits.
    if (names.has(name) || name in Object.prototype)
      throw new Error(`Invalid or duplicate activity route: ${method} ${path}`);
    names.add(name);
    return { parameter: name };
  });
}

/**
 * The address of a route row: two rows at one address serve the same requests, since a parameter's
 * name does not change which segments it takes.
 */
function routeAddress(method: string, path: string): string {
  const shape = segmentsOf(method, path).map((segment) =>
    "literal" in segment ? segment.literal : "{}"
  );
  return `${method} ${shape.join("/")}`;
}

/** The names of a route path's `{name}` segments, in their order. */
export function pathParameters(method: string, path: string): string[] {
  return segmentsOf(method, path).flatMap((segment) =>
    "parameter" in segment ? [segment.parameter] : []
  );
}

// Templates of another method or length never match the same path, but they are ordered by those
// first all the same: the sort needs one total order, and a comparison that called them equal
// would let a short template between two long ones change which of the two is tried first.
// Within one method and length, a literal is more specific than a parameter at the first segment
// where two templates differ.
function bySpecificity<T>(left: Template<T>, right: Template<T>): number {
  if (left.method !== right.method) return left.method < right.method ? -1 : 1;
  if (left.segments.length !== right.segments.length)
    return left.segments.length - right.segments.length;
  for (const [index, segment] of left.segments.entries()) {
    const other = right.segments[index];
    if (other !== undefined && "literal" in segment !== "literal" in other)
      return "literal" in segment ? -1 : 1;
  }
  return 0;
}

const unreserved = /^[A-Za-z0-9._~-]$/;

/**
 * A request path with each percent-encoded unreserved character decoded: RFC 3986 (6.2.2.2) makes
 * the two forms one path, and Go's ServeMux, which serves Dispatch's routes, matches the decoded
 * form, so `/api/%76%32/x` is `/api/v2/x`. Other escapes, such as `%2F` and `%3A`, stay as sent.
 */
export function normalizedPath(path: string): string {
  return path.replace(/%[0-9A-Fa-f]{2}/g, (encoded) => {
    const character = String.fromCharCode(Number.parseInt(encoded.slice(1), 16));
    return unreserved.test(character) ? character : encoded;
  });
}

function decodeSegment(segment: string): string | undefined {
  try {
    return decodeURIComponent(segment);
  } catch {
    return undefined;
  }
}

/**
 * The one lookup from a request's method and path (`normalizedPath`) to its route row. A literal
 * path wins over a template; among templates, a literal segment wins over a parameter where they
 * first differ. A parameter takes one non-empty segment, percent-decoded; a segment that does not
 * decode matches no parameter. Throws on two rows at one address (`routeAddress`).
 */
export function routeTable<T>(
  entries: Iterable<RouteEntry<T>>
): (method: string, path: string) => RouteMatch<T> | undefined {
  const literals = new Map<string, T>();
  const templates: Template<T>[] = [];
  const addresses = new Set<string>();
  for (const { method, path, value } of entries) {
    const address = routeAddress(method, path);
    if (addresses.has(address))
      throw new Error(`Invalid or duplicate activity route: ${method} ${path}`);
    addresses.add(address);
    const segments = segmentsOf(method, path);
    if (segments.every((segment) => "literal" in segment)) literals.set(`${method} ${path}`, value);
    else templates.push({ method, segments, value });
  }
  templates.sort(bySpecificity);
  return (method, sent) => {
    const path = normalizedPath(sent);
    const literal = literals.get(`${method} ${path}`);
    if (literal !== undefined) return { value: literal, params: {} };
    const given = path.split("/");
    for (const template of templates) {
      if (template.method !== method || template.segments.length !== given.length) continue;
      const params: Record<string, string> = {};
      const matched = template.segments.every((segment, index) => {
        const raw = given[index] ?? "";
        if ("literal" in segment) return segment.literal === raw;
        const value = raw === "" ? undefined : decodeSegment(raw);
        if (value === undefined) return false;
        params[segment.parameter] = value;
        return true;
      });
      if (matched) return { value: template.value, params };
    }
    return undefined;
  };
}
