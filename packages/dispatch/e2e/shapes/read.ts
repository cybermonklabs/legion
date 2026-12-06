/** The one request function through which the census of production (`shapes/census.ts`,
 *  dispatch://INFRA-7740/spec R1) reads Dispatch, so the census and any later reader of the same
 *  counts read the same answers by the same code.
 *
 *  It sends GET alone: any other method throws before any request is sent. It records each read as
 *  `{method, path, query, status}`, where `path` is the route's pattern with each parameter named
 *  (`/api/v2/projects/{key}/issues`) and `query` the query with each value that names a row
 *  written as its name (`after={id}&limit=1000`, `limit=1&parent={key}`), so no recorded read
 *  holds a project key, an issue key or an event id. A non-2xx answer throws with the pattern, the
 *  query and the status. */

/** A query value that names a row: an id or a key, sent as itself and recorded as `{id}` or
 *  `{key}`. */
export interface Named {
  readonly name: "id" | "key";
  readonly value: string | number;
}

/** A query value that names a row by its id (`after`, `before`). */
export function idValue(value: number): Named {
  return { name: "id", value };
}

/** A query value that names a row by its key (`parent`). */
export function keyValue(value: string): Named {
  return { name: "key", value };
}

/** A request's query: each parameter once, sent in the order of its name. */
export type Query = Readonly<Record<string, string | number | boolean | Named>>;

/** One read as the census records it. */
export interface Read {
  readonly method: string;
  readonly path: string;
  readonly query: string;
  readonly status: number;
}

/** Sends `method path?query` with `params` filling the pattern's `{name}`s, and answers the
 *  parsed JSON body. */
export type RequestFunction = (
  method: string,
  path: string,
  query?: Query,
  params?: Readonly<Record<string, string>>
) => Promise<unknown>;

export interface DispatchReader {
  readonly request: RequestFunction;
  /** Every read answered so far, in the order it was sent. */
  readonly reads: readonly Read[];
}

/** A reader of the Dispatch at `baseUrl` with the bearer `token`. */
export function dispatchReader({
  baseUrl,
  token,
}: {
  readonly baseUrl: string;
  readonly token: string;
}): DispatchReader {
  const reads: Read[] = [];
  const origin = baseUrl.replace(/\/+$/, "");
  const request: RequestFunction = async (method, path, query = {}, params = {}) => {
    if (method !== "GET") throw new Error(`census sends GET alone, not ${method} ${path}`);
    const unused = new Set(Object.keys(params));
    const filled = path.replace(/\{(\w+)\}/g, (_, name: string) => {
      const value = params[name];
      if (value === undefined) throw new Error(`${path} names {${name}}, which no parameter fills`);
      unused.delete(name);
      return encodeURIComponent(value);
    });
    if (unused.size > 0) throw new Error(`${path} names no {${[...unused].join("}, {")}}`);
    const names = Object.keys(query).sort();
    const sent = names
      .map((name) => {
        const value = query[name] ?? "";
        return `${name}=${encodeURIComponent(typeof value === "object" ? value.value : value)}`;
      })
      .join("&");
    const recorded = names
      .map((name) => {
        const value = query[name] ?? "";
        return `${name}=${typeof value === "object" ? `{${value.name}}` : value}`;
      })
      .join("&");
    const response = await fetch(`${origin}${filled}${sent === "" ? "" : `?${sent}`}`, {
      headers: { accept: "application/json", authorization: `Bearer ${token}` },
      method,
    });
    reads.push({ method, path, query: recorded, status: response.status });
    if (!response.ok) {
      // The refusal's code, where its body names one, and never the rest of the body.
      const code = await response
        .json()
        .then((body: unknown) =>
          typeof body === "object" && body !== null ? Reflect.get(body, "code") : undefined
        )
        .catch(() => undefined);
      throw new Error(
        `${method} ${path}${recorded === "" ? "" : `?${recorded}`} answered ${response.status}` +
          (typeof code === "string" && /^[A-Z_]+$/.test(code) ? ` ${code}` : "")
      );
    }
    return response.json();
  };
  return { reads, request };
}
