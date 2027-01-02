export function eventLogOf(address: RequestInfo | URL): string | null {
  const { pathname, searchParams } = new URL(String(address));
  return pathname === "/api/v2/events" ? searchParams.get("issue") : null;
}

export function eventPage<Event>(items: readonly Event[]) {
  return { items, total: null, limit: 200, offset: 0, next: null };
}
