/** The manifest chunks and routes the rows of `bundle-budget.test.ts` and
 *  `today-chunks-routes.test.ts` hand the readers of `web/scripts/route-chunks.ts`. `bun test`
 *  collects only files with a `test` or `spec` token in their names, so this module runs nowhere of
 *  its own. */

import type { ManifestChunk } from "../../web/scripts/route-chunks";
import type { RouteEntry } from "../../web/src/route-data";

/** A chunk of the parsed manifest: no import, and no entry, unless `fields` gives one. */
export function chunk(file: string, fields: Partial<ManifestChunk> = {}): ManifestChunk {
  return {
    dynamicImports: [],
    file,
    imports: [],
    isDynamicEntry: false,
    isEntry: false,
    src: null,
    ...fields,
  };
}

/** The reader of `table` by key, for a table given for every key the code reads: a key the row
 *  gives no value for fails the row, naming `what` it read. */
export function lookup<T>(table: Readonly<Record<string, T>>, what: string) {
  return (key: string): T => {
    const value = table[key];
    if (value === undefined) {
      throw new Error(`the code read the ${what} of ${key}, which the row gives none for`);
    }
    return value;
  };
}

export const ANSWERS: RouteEntry = {
  id: "answers",
  paths: ["/answers"],
  module: "features/answers/AnswersPage.tsx",
  component: "AnswersPage",
  load: "lazy",
};
export const INBOX: RouteEntry = {
  id: "inbox",
  paths: ["/", "/credentials/*"],
  module: "inbox-page.tsx",
  component: "InboxPage",
  load: "eager",
};
export const ISSUE: RouteEntry = {
  id: "issue",
  paths: ["/issues/:key/*"],
  module: "features/issue-page/IssuePage.tsx",
  component: "IssuePage",
  load: "lazy",
};

/** A route's page module as a manifest key names it, and as a source map names it. */
export const ANSWERS_SRC = "src/features/answers/AnswersPage.tsx";
export const WEB = "packages/dispatch/web/src";
