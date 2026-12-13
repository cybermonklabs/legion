import type { DispatchToolRoute, DispatchToolSpec } from "@legion/contracts";
import { gatedWriteRefusal } from "./api";
import type { CommandContext, DispatchToolResult, ToolArguments } from "./context";
import { withWriteRecipients } from "./results";

/** A path argument's value, or undefined when absent or explicitly empty. */
function named(args: ToolArguments, name: string): unknown {
  const value = args[name];
  return value === undefined || value === "" ? undefined : value;
}

/**
 * The route of `routes` a call takes: the first whose every placeholder an argument of the call
 * fills, the order the Dispatch server chooses a row in. Undefined where none is filled.
 */
export function boundRoute(
  routes: readonly DispatchToolRoute[],
  args: ToolArguments
): DispatchToolRoute | undefined {
  return routes.find((route) =>
    Object.values(route.params ?? {}).every((argument) => named(args, argument) !== undefined)
  );
}

/**
 * Calls the route of `routes` the arguments fill, as the route binds them: each placeholder of
 * its path filled by its argument, each query argument the call names sent as a query parameter
 * under its own name, and, for every method but GET, a JSON body of each body argument the call
 * names, under its own name, with the session's actor beside them. The answer is the route's JSON
 * body, printed compact, and the answer's ETag, where it names one, goes in the result's details
 * (`details.etag`) and not the text. A spec that sets `printsETag` adds a line `ETag: <tag>` after
 * a GET's JSON. A route but GET carries the answer's recipients (`write_recipients`) in the
 * result's details, and prints the answer as it came, as `dispatch api` does: an answer that names
 * none, from an older server or a route that stores nothing, adds nothing. AskGate reviews no such
 * command, so in a session whose AskGate reviews Dispatch writes, a route but GET is refused before
 * anything is sent (`gatedWriteRefusal`). `dispatch api` sends any method there; this gate covers
 * only commands whose specs bind routes.
 */
export async function callBoundRoute(
  context: Pick<CommandContext, "client" | "args" | "actor" | "input">,
  routes: readonly DispatchToolRoute[],
  printsETag = false
): Promise<DispatchToolResult> {
  const { client, args, actor, input } = context;
  const route = boundRoute(routes, args);
  if (route === undefined) {
    const wanted = routes
      .map((each) => Object.values(each.params ?? {}).join(" and "))
      .join(", or ");
    throw new Error(`these arguments fill no route of this command: name ${wanted}`);
  }
  if (route.method !== "GET") {
    const refusal = gatedWriteRefusal(input.tool, input.env ?? {});
    if (refusal !== undefined) throw refusal;
  }
  const params = route.params ?? {};
  const path = route.path
    .split("/")
    .filter((segment) => segment !== "")
    .map((segment) => {
      const placeholder = /^\{(.+)\}$/.exec(segment)?.[1];
      return placeholder === undefined ? segment : String(named(args, params[placeholder] ?? ""));
    });
  const query: Record<string, unknown> = {};
  for (const name of route.query ?? []) {
    const value = args[name];
    if (value !== undefined) query[name] = value;
  }
  let body: Record<string, unknown> | undefined;
  if (route.method !== "GET") {
    body = {};
    for (const name of route.body ?? []) {
      if (args[name] !== undefined) body[name] = args[name];
    }
    body["actor"] = actor;
  }
  const { answer, etag } = await client.callRoute(route, path, { body, query });
  const json = answer === undefined ? "" : JSON.stringify(answer);
  const result = {
    text:
      printsETag && route.method === "GET" && etag !== undefined ? `${json}\nETag: ${etag}` : json,
    details: {
      route: `${route.method} ${route.path}`,
      answer,
      ...(etag === undefined ? {} : { etag }),
    },
  };
  return route.method === "GET" ? result : withWriteRecipients(result, answer, { json: true });
}

/** The command of a spec that binds its routes: its route called as `callBoundRoute` calls it,
 *  with the ETag line where the spec sets `printsETag`. */
export function routeCommand(
  spec: Pick<DispatchToolSpec, "printsETag"> & { readonly routes: readonly DispatchToolRoute[] }
): (context: CommandContext) => Promise<DispatchToolResult> {
  return (context) => callBoundRoute(context, spec.routes, spec.printsETag === true);
}
