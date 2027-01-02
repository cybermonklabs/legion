export function pageOf(rows: readonly unknown[], { searchParams }: Pick<URL, "searchParams">) {
  const limit = Number(searchParams.get("limit") ?? 50);
  const offset = Number(searchParams.get("offset") ?? 0);
  return { items: rows.slice(offset, offset + limit), total: rows.length, limit, offset };
}

export function askPage<Row extends { readonly waiting_on?: string | undefined }>(
  rows: readonly Row[],
  asOf: string,
  query: Pick<URL, "searchParams"> = { searchParams: new URLSearchParams({ limit: "200" }) }
) {
  return {
    ...pageOf(rows, query),
    count: rows.length,
    waiting_on_human: rows.filter((row) => row.waiting_on === "human").length,
    waiting_on_agent: rows.filter((row) => row.waiting_on === "agent").length,
    as_of: asOf,
  };
}
