import type { BrowserContext, Page } from "@playwright/test";

export async function serveWithoutDisplayTrees(
  target: BrowserContext | Page
): Promise<ReadonlySet<string>> {
  const taken = new Set<string>();
  await target.route(
    (url) => /^\/api\/v[12]\//.test(url.pathname),
    async (route) => {
      const { pathname } = new URL(route.request().url());
      const response = await route.fetch();
      if (/\/(decisions|versions\/[12])$/.test(pathname)) {
        await route.fulfill({ response });
        return;
      }
      const body = (await response.text()).replaceAll(
        /"([a-z_]+_tree)":/g,
        (_field, name: string) => {
          taken.add(`${pathname} ${name}`);
          return '"dropped_tree":';
        }
      );
      const headers = { ...response.headers() };
      delete headers["content-encoding"];
      delete headers["content-length"];
      await route.fulfill({ body, headers, status: response.status() });
    }
  );
  return taken;
}
