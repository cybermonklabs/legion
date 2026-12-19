import type { BrowserContext, Page } from "@playwright/test";

import type { Read } from "./landing-waves";

interface RegistryScope {
  readonly sessions: readonly string[];
  readonly roles: readonly string[];
}

interface DrawnScope extends RegistryScope {
  readonly unresolved: readonly string[];
}

export interface ScopeEvidence {
  /** The existing registry's complete cut, observed before its first scoped request starts. */
  readonly initial: RegistryScope;
  readonly registered: RegistryScope;
  /** Named DOM at the first settled display, not the early readers that draw nothing. */
  readonly drawn: DrawnScope;
}

const ordered = (values: Iterable<string>): string[] => [...new Set(values)].sort();

export function requestedScope(reads: readonly Pick<Read, "pathname" | "search">[]): RegistryScope {
  const states = reads.filter((read) => read.pathname === "/api/v1/agents/states");
  return {
    roles: ordered(states.flatMap((read) => new URLSearchParams(read.search).getAll("role"))),
    sessions: ordered(states.flatMap((read) => new URLSearchParams(read.search).getAll("id"))),
  };
}

declare global {
  interface Window {
    __dispatchRegistryBeforeRead?: (chunks: readonly (readonly string[])[]) => void;
    __dispatchInitialRegistryScope?: readonly string[];
  }
}

/** Observe the existing registry, not a second collector. Copy the first already-cut scope in
 *  the query-cache fetch event, before HTTP starts, including every chunk. Later registrations
 *  cannot rewrite that evidence, and reading it neither cuts nor changes the registry's set. */
export async function observeRegistryScope(context: BrowserContext): Promise<void> {
  await context.addInitScript(() => {
    window.__dispatchRegistryBeforeRead = (chunks) => {
      window.__dispatchInitialRegistryScope ??= chunks.flat();
    };
  });
}

export async function initialRegistryScope(page: Page): Promise<RegistryScope | undefined> {
  // Callers have settled the display; this snapshot is written once, before the first scoped request.
  const values = await page.evaluate(() => window.__dispatchInitialRegistryScope);
  if (values === undefined) return undefined;
  return {
    roles: ordered(
      values
        .filter((value) => value.startsWith("role:"))
        .map((value) => value.slice("role:".length))
    ),
    sessions: ordered(
      values
        .filter((value) => value.startsWith("session:"))
        .map((value) => value.slice("session:".length))
    ),
  };
}

/** Read exactly the names the DOM draws. Offscreen rows still count; collapsed, hidden and
 *  unmounted content does not. Session references are links rather than AgentName spans, and an
 *  unheld role is a missing reference rather than a link, so neither can be omitted here. */
export async function drawnScope(page: Page): Promise<DrawnScope> {
  return page.evaluate(() => {
    const sessions = new Set<string>();
    const roles = new Set<string>();
    const unresolved = new Set<string>();
    for (const element of document.querySelectorAll<HTMLElement>(
      "[data-agent-name], a[href], [data-dispatch-missing]"
    )) {
      if (
        element.getClientRects().length === 0 ||
        element.closest('[hidden], [aria-hidden="true"]')
      )
        continue;
      let visible = true;
      for (
        let parent: HTMLElement | null = element;
        parent !== null;
        parent = parent.parentElement
      ) {
        const style = getComputedStyle(parent);
        if (
          style.display === "none" ||
          style.visibility === "hidden" ||
          style.visibility === "collapse"
        ) {
          visible = false;
          break;
        }
      }
      if (!visible) continue;
      const session = element.dataset.agentName;
      if (session !== undefined) {
        sessions.add(session);
        if (element.dataset.agentState === "unknown" || element.textContent?.trim() === "")
          unresolved.add(session);
      }
      const href = element.getAttribute("href");
      if (href !== null) {
        const url = new URL(href, location.href);
        const match = /^\/agents\/([^/]+)(?:\/live)?$/.exec(url.pathname);
        if (match?.[1] !== undefined) sessions.add(decodeURIComponent(match[1]));
        if (url.pathname === "/agents") {
          const role = url.searchParams.get("role");
          if (role !== null) roles.add(role);
        }
      }
      const missing = element.getAttribute("data-dispatch-missing");
      if (missing?.startsWith("dispatch://role/"))
        roles.add(decodeURIComponent(missing.slice("dispatch://role/".length)));
      if (missing?.startsWith("dispatch://agent/")) {
        const id = decodeURIComponent(missing.slice("dispatch://agent/".length));
        sessions.add(id);
        unresolved.add(id);
      }
    }
    return {
      roles: [...roles].sort(),
      sessions: [...sessions].sort(),
      unresolved: [...unresolved].sort(),
    };
  });
}

export function scopeEvidence(
  reads: readonly Read[],
  drawn: DrawnScope,
  initial: RegistryScope | undefined
): ScopeEvidence {
  const states = reads.filter((read) => read.pathname === "/api/v1/agents/states");
  if (initial === undefined && states.length > 0)
    throw new Error("No registry scope was captured before its first scoped request");
  return {
    drawn,
    initial: initial ?? { roles: [], sessions: [] },
    registered: requestedScope(states),
  };
}

export function scopeFaults(evidence: ScopeEvidence): string[] {
  const faults: string[] = [];
  for (const kind of ["sessions", "roles"] as const) {
    for (const value of evidence.registered[kind]) {
      if (!evidence.initial[kind].includes(value))
        faults.push(`${kind}: ${value} registered after the first scoped request`);
    }
    for (const value of new Set([...evidence.initial[kind], ...evidence.registered[kind]])) {
      if (!evidence.drawn[kind].includes(value))
        faults.push(`${kind}: ${value} registered only for hidden content`);
    }
    for (const value of evidence.drawn[kind]) {
      if (!evidence.initial[kind].includes(value))
        faults.push(`${kind}: drawn ${value} missing from initial registered scope`);
    }
  }
  for (const value of evidence.drawn.unresolved)
    faults.push(`missing final name/state for ${value}`);
  return faults;
}

export function scopeReport(evidence: ScopeEvidence): string {
  return `initial scope ${JSON.stringify(evidence.initial)}; registered ${JSON.stringify(evidence.registered)}; drawn ${JSON.stringify(evidence.drawn)}`;
}
