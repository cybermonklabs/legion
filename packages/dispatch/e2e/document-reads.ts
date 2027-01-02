const DOCUMENT = /^\/api\/v2\/artifacts\/([^/]+)$/u;

function reads(url: URL, query: string, id: string | undefined): boolean {
  const named = DOCUMENT.exec(url.pathname)?.[1];
  return (
    named !== undefined &&
    (id === undefined || named === id) &&
    url.searchParams.toString() === query
  );
}

export function readsDocument(url: URL, id?: string): boolean {
  return reads(url, "", id);
}

export function readsBlocks(url: URL, id?: string): boolean {
  return reads(url, "include=blocks", id);
}

export function readsText(url: URL, id?: string): boolean {
  return reads(url, "include=text", id);
}

export function readsTextWithBlocks(url: URL, id?: string): boolean {
  return reads(url, "include=text&include=blocks", id);
}
