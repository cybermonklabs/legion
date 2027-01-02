export function pageOf(rows: readonly unknown[], url: URL) {
  const limit = Number(url.searchParams.get("limit") ?? 50);
  const offset = Number(url.searchParams.get("page_token") ?? url.searchParams.get("offset") ?? 0);
  const end = offset + limit;
  const following = new URL(url);
  following.searchParams.delete("offset");
  following.searchParams.set("page_token", String(end));
  return {
    items: rows.slice(offset, end),
    total: rows.length,
    limit,
    offset,
    next: end < rows.length ? `${following.pathname}${following.search}` : null,
  };
}
