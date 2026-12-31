import type { Page } from "@playwright/test";

import { apiPath, isApiPath } from "./api-path";
import type { SourceKind } from "./question-map-fixture";

export const SOURCE_KINDS: readonly SourceKind[] = ["comment", "ask", "message"];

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
      const { pathname, searchParams } = new URL(request.url());
      const path = apiPath(pathname) ?? "";
      const questionMap =
        path === "references/questions" || (path === "asks" && searchParams.has("source"));
      const selected =
        kinds.length === SOURCE_KINDS.length ||
        kinds.some((kind) => path.split("/").includes(`${kind}s`));
      if (request.method() !== "GET" || questionMap || !selected) {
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
