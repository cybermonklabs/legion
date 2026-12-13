/** The landing read as the rows see it: `GET /api/v1/landing`, the one read a cold page makes for
 *  its viewer, whose answer carries the viewer, the shell every page draws and the page its
 *  address names, each part seeded under the key the route it stands in for already uses
 *  (`web/src/api/queries.ts`, `readLanding`).
 *
 *  The route's path, the tests a row matches its requests by, the one way a row reads the answer
 *  the page was given and the one way it rewrites that answer are written here once, so no row
 *  spells the route or the answer's shape again. Every test here reads a URL, the watch reads
 *  answers the page was given and every rewrite answers a request the page already sent: nothing
 *  here changes what the page asks for. */
import type { Page } from "@playwright/test";

import type {
  LandingInboxPage,
  LandingIssueDocument,
  LandingIssuePage,
  LandingResponse,
  LandingShell,
} from "../web/src/api/types";

/** The landing route's path. */
export const LANDING_PATH = "/api/v1/landing";

/** Whether `url` is a landing read, whatever page it asks for. */
export function isLanding(url: URL): boolean {
  return url.pathname === LANDING_PATH;
}

/** The issue whose page `url` asks the landing for (`?page=issue&key=`), or `undefined` where
 *  `url` is no landing of an issue's page. */
export function issueLandingKey(url: URL): string | undefined {
  if (!isLanding(url) || url.searchParams.get("page") !== "issue") return undefined;
  return url.searchParams.get("key") ?? undefined;
}

/** Whether `url` is the landing of issue `key`'s page, whose one answer carries that issue and
 *  the parts of its page (`web/src/api/queries.ts`, `seedIssuePage`). */
export function isIssueLanding(url: URL, key: string): boolean {
  return issueLandingKey(url) === key;
}

/** Whether `url` is a read the page makes for its viewer: the landing, and the `GET /auth/whoami`
 *  the page falls back to where the landing failed in a way that is not the answer itself
 *  (`web/src/api/queries.ts`, `refusalIsTheAnswer`). A row about a failing viewer read answers
 *  both, since the page reads whichever of them it is given. */
export function isViewerRead(url: URL): boolean {
  return isLanding(url) || url.pathname === "/auth/whoami";
}

/** Every answer `page` is given to a landing read from here on, in the order the answers arrive:
 *  the server's own, or what a rewrite made of it (`rewriteLanding`). A row reads from it what a
 *  landing carried, which no request of the page shows: a part the landing carries is a read the
 *  page sends no route for (`web/src/api/queries.ts`, `readLanding`). The call this returns
 *  resolves once the body of every answer given so far has been read, so a row that has seen the
 *  page draw from a landing finds that landing's answer in it. A refused landing, whose body is no
 *  answer, is left out, and so is one whose page closed before its body was read. */
export function watchLandings(page: Page): () => Promise<LandingResponse[]> {
  const answers: Promise<LandingResponse | undefined>[] = [];
  page.on("response", (response) => {
    if (!isLanding(new URL(response.url())) || !response.ok()) return;
    answers.push(response.json().catch(() => undefined));
  });
  return async () =>
    (await Promise.all(answers)).flatMap((answer) => (answer === undefined ? [] : [answer]));
}

/** Answers every landing `page` reads with the server's own answer as `edit` changes it: each
 *  request reaches the server, and the page is given that answer's status and headers with the
 *  body `edit` makes of it. */
export async function rewriteLanding(
  page: Page,
  edit: (answer: LandingResponse) => LandingResponse
): Promise<void> {
  await page.route(isLanding, async (route) => {
    const response = await route.fetch();
    await route.fulfill({ json: edit((await response.json()) as LandingResponse), response });
  });
}

/**
 * `answer` with each of its shell's `parts` null, so the page reads each of those lists on its own
 * route. A landing carries each list and seeds it under the key the page reads it by
 * (`web/src/api/queries.ts`, `seedShell`), and a page given it asks that route not at all on its
 * first load. Null is what a Dispatch that could not read the part answers, and the seed leaves
 * a null part for its own route on purpose, so this is the page's own fallback.
 */
function shellWithout(answer: LandingResponse, ...parts: (keyof LandingShell)[]): LandingResponse {
  const shell: LandingShell = { ...answer.shell };
  for (const part of parts) shell[part] = null;
  return { ...answer, shell };
}

/** A member of an issue's page the landing carries, other than its document. */
type IssuePageMember = Exclude<keyof LandingIssuePage, "document">;

/** A member of an issue's page the landing answers null where it could not read it. */
type NullableMember = {
  [Member in IssuePageMember]-?: null extends LandingIssuePage[Member] ? Member : never;
}[IssuePageMember];

/** Each member of an issue's page the landing leaves out where it carries none, rather than
 *  answering it null: a part a Dispatch before it never sent, which the page reads the same way. */
const LEFT_OUT: Readonly<Record<Exclude<IssuePageMember, NullableMember>, true>> = {
  cited: true,
  reference_targets: true,
  thread_reads: true,
};

/** Whether `member` is one the landing leaves out rather than answers null (`LEFT_OUT`). */
function leftOut(member: IssuePageMember): member is keyof typeof LEFT_OUT {
  return Object.hasOwn(LEFT_OUT, member);
}

/** The prefix that names a member of the issue page's document rather than of the page. */
const DOCUMENT_PART = "document.";

/** A part of an issue's page as the landing names it: a member of the page, or a member of its
 *  document (`document.blocks`). */
type IssuePagePart = IssuePageMember | `document.${keyof LandingIssueDocument}`;

/** `answer` with each of its issue page's `parts` null, or left out where the landing leaves that
 *  part out rather than answering it null (`LEFT_OUT`), so the page reads each on its own route,
 *  for the reason `shellWithout` gives (`web/src/api/queries.ts`, `seedIssuePage`). An answer
 *  that carries no issue page - another page's landing - is left as it is, and so is the
 *  document of an issue page that carries none. */
function issuePageWithout(answer: LandingResponse, ...parts: IssuePagePart[]): LandingResponse {
  const landed = answer.page.issue;
  if (landed === null) return answer;
  const issue: LandingIssuePage = { ...landed };
  const document = landed.document === null ? null : { ...landed.document };
  for (const part of parts) {
    if (part.startsWith(DOCUMENT_PART)) {
      if (document !== null) {
        document[part.slice(DOCUMENT_PART.length) as keyof LandingIssueDocument] = null;
      }
    } else {
      const member = part as IssuePageMember;
      if (leftOut(member)) delete issue[member];
      else issue[member] = null;
    }
  }
  return { ...answer, page: { ...answer.page, issue: { ...issue, document } } };
}

/** Answers this page's landing with each of its shell's `parts` null (`shellWithout`). */
export async function landingWithout(page: Page, ...parts: (keyof LandingShell)[]): Promise<void> {
  await rewriteLanding(page, (answer) => shellWithout(answer, ...parts));
}

/** Answers this page's landing of an issue's page with each of that page's `parts` null
 *  (`issuePageWithout`). */
export async function issueLandingWithout(page: Page, ...parts: IssuePagePart[]): Promise<void> {
  await rewriteLanding(page, (answer) => issuePageWithout(answer, ...parts));
}

/** A member of an Inbox page the landing answers null where it could not read it. */
type InboxPageMember = {
  [Member in keyof LandingInboxPage]-?: null extends LandingInboxPage[Member] ? Member : never;
}[keyof LandingInboxPage];

/** Answers this page's landing of an actual Inbox page with each of that page's `parts` null, as a
 *  Dispatch that could not read them answers, so the page reads each on its own route, for the
 *  reason `shellWithout` gives (`web/src/api/queries.ts`, `seedInboxPage`). A landing of another
 *  page, which carries no Inbox page, is left as it is. */
export async function inboxLandingWithout(page: Page, ...parts: InboxPageMember[]): Promise<void> {
  await rewriteLanding(page, (answer) => {
    const landed = answer.page.inbox;
    if (landed === null) return answer;
    const inbox: LandingInboxPage = { ...landed };
    for (const part of parts) inbox[part] = null;
    return { ...answer, page: { ...answer.page, inbox } };
  });
}
