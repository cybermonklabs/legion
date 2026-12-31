import type { ServiceState } from "./types";

function canonical(value: unknown): unknown {
  if (typeof value === "bigint") return { bigint: value.toString() };
  if (value instanceof Uint8Array) return Array.from(value);
  if (value instanceof Map)
    return [...value]
      .map(([key, item]) => [key, canonical(item)])
      .sort((a, b) => (String(a[0]) < String(b[0]) ? -1 : String(a[0]) > String(b[0]) ? 1 : 0));
  if (Array.isArray(value)) return value.map(canonical);
  if (value !== null && typeof value === "object")
    return Object.fromEntries(
      Object.entries(value)
        .sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0))
        .map(([key, item]) => [key, canonical(item)])
    );
  return value;
}

/** @internal Completed calls cannot change the service's future; queued calls retain their wire bytes and answer association. */
export function stateText(state: ServiceState, now: number): string {
  const { asked, notices: _n, output: _o, order: _i, pending, ...rest } = state;
  return JSON.stringify(
    canonical({
      now,
      ...rest,
      pending: pending.map((item) =>
        item.kind === "request"
          ? {
              connection: asked[item.call]?.connection,
              kind: item.kind,
              call: item.call,
              at: item.at,
              request: asked[item.call]?.request,
              fault: item.fault,
            }
          : {
              kind: item.kind,
              at: item.at,
              frame: item.frame,
              call:
                item.call === undefined
                  ? undefined
                  : {
                      index: item.call,
                      connection: asked[item.call]?.connection,
                      request: asked[item.call]?.request,
                    },
            }
      ),
    })
  );
}
