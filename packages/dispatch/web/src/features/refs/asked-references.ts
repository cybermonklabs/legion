import { buildDispatchReference, parseNodeReference } from "./routes";

export function addAskedReference(asked: Set<string>, reference: string): void {
  const route = parseNodeReference(reference);
  // The server refuses a whole lookup for one address it holds no node for, such as a default task.
  if (route === undefined) return;
  asked.add(reference);
  if (route.kind === "spec" && route.block === undefined) {
    asked.add(buildDispatchReference({ key: route.key, kind: "issue" }));
  }
}
