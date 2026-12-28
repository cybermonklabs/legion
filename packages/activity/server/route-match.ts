/** A route row as a table finds it: a method and a path whose `{name}` segments are parameters. */
export type RouteEntry<T> = { method: string; path: string; value: T };
export type RouteMatch<T> = { value: T; params: Readonly<Record<string, string>> };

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
    if (names.has(name)) throw new Error(`Invalid or duplicate activity route: ${method} ${path}`);
    names.add(name);
    return { parameter: name };
  });
}

/**
 * The address of a route row: two rows at one address serve the same requests, since a parameter's
 * name does not change which segments it takes.
 */
export function routeAddress(method: string, path: string): string {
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

// At the first segment where two templates differ, a literal is more specific than a parameter.
// Two templates of different lengths never match one path, so their order does not matter.
function bySpecificity<T>(left: Template<T>, right: Template<T>): number {
  for (const [index, segment] of left.segments.entries()) {
    const other = right.segments[index];
    if (other === undefined) return 0;
    if ("literal" in segment !== "literal" in other) return "literal" in segment ? -1 : 1;
  }
  return 0;
}

function decodeSegment(segment: string): string | undefined {
  try {
    return decodeURIComponent(segment);
  } catch {
    return undefined;
  }
}

/**
 * The one lookup from a request's method and path to its route row. A literal path wins over a
 * template; among templates, a literal segment wins over a parameter where they first differ. A
 * parameter takes one non-empty segment, percent-decoded; a segment that does not decode matches
 * no parameter. Throws on two rows at one address (`routeAddress`).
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
  return (method, path) => {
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
