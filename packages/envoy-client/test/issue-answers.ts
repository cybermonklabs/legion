export function pageOf<Row>(rows: readonly Row[], query = new URLSearchParams()) {
  const offset = Number(query.get("offset") ?? 0);
  const limit = Number(query.get("limit") ?? 200);
  return { items: rows.slice(offset, offset + limit), total: rows.length, limit, offset };
}

export function eventPage<Event extends { readonly seq: number }>(
  events: readonly Event[],
  query: URLSearchParams
) {
  const after = Number(query.get("after") ?? 0);
  return pageOf(
    events.filter((event) => event.seq > after),
    query
  );
}

export function partsAskedIn(query: URLSearchParams): readonly string[] {
  const parts = query.getAll("include");
  return query.getAll("exclude").includes("artifacts") ? parts : ["artifacts", ...parts];
}

export function onlyAsked<Read extends object, Member extends keyof Read & string>(
  issue: Read,
  members: readonly Member[],
  query: URLSearchParams
): Omit<Read, Member> & Partial<Pick<Read, Member>> {
  const asked = partsAskedIn(query);
  const left = Object.entries(issue).filter(
    ([name]) => !members.some((member) => member === name) || asked.includes(name)
  );
  return Object.fromEntries(left) as Omit<Read, Member> & Partial<Pick<Read, Member>>;
}

export function withoutVersions<Row extends object>(artifact: Row): Omit<Row, "versions"> {
  const { versions: _versions, ...row } = artifact as Row & { readonly versions?: unknown };
  return row;
}
