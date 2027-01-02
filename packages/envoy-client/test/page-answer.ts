export function pageOf(rows: readonly unknown[], { searchParams }: Pick<URL, "searchParams">) {
  const limit = Number(searchParams.get("limit") ?? 50);
  const offset = Number(searchParams.get("offset") ?? 0);
  return { items: rows.slice(offset, offset + limit), total: rows.length, limit, offset };
}
