import type { Page } from "@playwright/test";

import { apiPath, isApiPath } from "./api-path";
import type { SourceKind } from "./question-map-fixture";

export const SOURCE_KINDS: readonly SourceKind[] = ["comment", "ask", "message"];

export function questionMapOf(
  url: URL
): { readonly id: string; readonly kind: string } | undefined {
  const path = apiPath(url.pathname);
  const { searchParams } = url;
  if (path === "references/questions") {
    return { id: searchParams.get("id") ?? "", kind: searchParams.get("kind") ?? "" };
  }
  const source = path === "asks" ? searchParams.get("source") : null;
  if (source === null) return undefined;
  const [kind = "", id = ""] = source.split(":");
  return { id, kind };
}

export async function stripQuestionDocuments(
  page: Pick<Page, "route">,
  kinds: readonly SourceKind[]
): Promise<{ fields: number }> {
  const removed = { fields: 0 };
  if (kinds.length === 0) return removed;
  await page.route(
    ({ pathname }) => isApiPath(pathname),
    async (route) => {
      const request = route.request();
      const url = new URL(request.url());
      const path = apiPath(url.pathname) ?? "";
      const selected =
        kinds.length === SOURCE_KINDS.length ||
        kinds.some((kind) => path.split("/").includes(`${kind}s`));
      if (request.method() !== "GET" || questionMapOf(url) !== undefined || !selected) {
        await route.fallback();
        return;
      }
      const response = await route.fetch();
      if (!response.ok() || !response.headers()["content-type"]?.includes("application/json")) {
        await route.fulfill({ response });
        return;
      }
      const strip = (value: unknown): unknown => {
        if (Array.isArray(value)) return value.map(strip);
        if (value === null || typeof value !== "object") return value;
        return Object.fromEntries(
          Object.entries(value).flatMap(([key, child]) => {
            if (key === "question_document" || key === "ask_question_document") {
              removed.fields += 1;
              return [];
            }
            return [[key, strip(child)]];
          })
        );
      };
      const headers = Object.fromEntries(
        Object.entries(response.headers()).filter(
          ([key]) => key !== "content-encoding" && key !== "content-length"
        )
      );
      await route.fulfill({ headers, json: strip(await response.json()), response });
    }
  );
  return removed;
}
