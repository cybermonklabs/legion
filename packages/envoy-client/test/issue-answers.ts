export function partsAskedIn(query: URLSearchParams): readonly string[] {
  const parts = query.getAll("include");
  return query.getAll("exclude").includes("artifacts") ? parts : ["artifacts", ...parts];
}

export function asksForLegion(query: URLSearchParams): boolean {
  return partsAskedIn(query).includes("legion");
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
  const { versions, ...row } = artifact as Row & {
    readonly versions?: readonly { readonly number: number }[];
  };
  if (versions === undefined) return row;
  const latest = versions.length === 0 ? null : Math.max(...versions.map(({ number }) => number));
  return { ...row, latest_version: latest, version_count: versions.length };
}
