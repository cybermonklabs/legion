const NODES = "/api/v2/nodes";

function nodesAsked(read: string | URL): URLSearchParams | undefined {
  const sent = new URL(read, "http://page.test");
  return sent.pathname === NODES ? sent.searchParams : undefined;
}

export function citedNodesAsked(read: string | URL): string[] {
  return nodesAsked(read)?.getAll("ref") ?? [];
}

export function asksForCitedNodes(read: string | URL): boolean {
  return citedNodesAsked(read).length > 0;
}

export function asksForDecisions(read: string | URL, issue: string): boolean {
  const asked = nodesAsked(read);
  return asked?.get("issue") === issue && asked.get("kind") === "decision";
}

export function decisionsRead(issue: string, view?: "spec-marks"): string {
  const marks = view === undefined ? "" : `&view=${view}`;
  return `${NODES}?issue=${issue}&kind=decision&limit=200${marks}`;
}
