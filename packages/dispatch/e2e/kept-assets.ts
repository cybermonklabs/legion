import type { Route } from "@playwright/test";

export interface RewrittenAsset {
  readonly answer: {
    readonly body: string;
    readonly headers: Record<string, string>;
    readonly status: number;
  };
  readonly sites: number;
}

export type Rewrite = (source: string) => { readonly code: string; readonly sites: number };

interface Fetched {
  readonly asset: RewrittenAsset;
  readonly keep: boolean;
}

async function fetchRewritten(route: Route, rewrite: Rewrite): Promise<Fetched> {
  const response = await route.fetch();
  try {
    const { code, sites } = rewrite(await response.text());
    const headers = { ...response.headers() };
    delete headers["content-encoding"];
    delete headers["content-length"];
    const status = response.status();
    return {
      asset: { answer: { body: code, headers, status }, sites },
      keep: status === 200 && response.url() === route.request().url(),
    };
  } finally {
    await response.dispose();
  }
}

export function keptRewrites(rewrite: Rewrite): (route: Route) => Promise<RewrittenAsset> {
  const kept = new Map<string, Promise<Fetched>>();
  return async (route) => {
    const request = route.request();
    const url = request.url();
    if (request.method() !== "GET" || !new URL(url).pathname.startsWith("/assets/")) {
      return (await fetchRewritten(route, rewrite)).asset;
    }
    const earlier = kept.get(url);
    if (earlier !== undefined) {
      return (await earlier.catch(() => fetchRewritten(route, rewrite))).asset;
    }
    const fetched = fetchRewritten(route, rewrite);
    kept.set(url, fetched);
    const forget = () => {
      if (kept.get(url) === fetched) kept.delete(url);
    };
    void fetched.then((served) => {
      if (!served.keep) forget();
    }, forget);
    return (await fetched).asset;
  };
}
