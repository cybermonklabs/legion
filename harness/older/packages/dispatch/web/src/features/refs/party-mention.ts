import { mentionName } from "@legion/contracts/dispatch-mention-sign";

import type { PartyRoute } from "./routes";

export const roleTokenOnlyPattern = /^[a-z0-9-]+$/;
const sessionRouteIDPattern = /^[A-Za-z0-9_-]+$/;

export function sessionOfAddress(address: string): string | undefined {
  return address.startsWith("session:") ? address.slice("session:".length) : undefined;
}

export function partyOfAddress(address: string): PartyRoute | undefined {
  const session = sessionOfAddress(address);
  if (session !== undefined) {
    return sessionRouteIDPattern.test(session) ? { kind: "agent-session", session } : undefined;
  }
  if (address.startsWith("role:")) {
    const role = address.slice("role:".length);
    return roleTokenOnlyPattern.test(role) ? { kind: "role", role } : undefined;
  }
  return undefined;
}

export function deliveryAddressOf(route: PartyRoute): string | undefined {
  switch (route.kind) {
    case "agent-session":
      return sessionRouteIDPattern.test(route.session) ? `session:${route.session}` : undefined;
    case "role":
      return roleTokenOnlyPattern.test(route.role) ? `role:${route.role}` : undefined;
    case "person":
      return undefined;
  }
}

export function partyReference(route: PartyRoute): string {
  switch (route.kind) {
    case "agent-session":
      return `dispatch://agent/${route.session}`;
    case "role":
      return `dispatch://role/${route.role}`;
    case "person":
      return `dispatch://person/${route.login}`;
  }
}

const LINK_WORDS_MARKUP = /[[\]\\*_`~<&]/gu;

function linkWords(label: string): string {
  return label.replace(LINK_WORDS_MARKUP, (character) => `\\${character}`);
}

export function partyLink(name: string, reference: string): string {
  return `[${mentionName(linkWords(name))}](${reference})`;
}

export function partyMention(target: string, title: string): string | undefined {
  const route = partyOfAddress(target);
  if (route === undefined) return undefined;
  const named = title.trim();
  const words = named === "" || /[\r\n]/.test(named) ? target : named;
  return partyLink(words, partyReference(route));
}
