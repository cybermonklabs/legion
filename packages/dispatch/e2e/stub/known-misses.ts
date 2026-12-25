/** A read that one row of a recorded stubbed file sends in one project and that its recording
 *  does not answer: the replay aborts it and does not fail the row. `read` is the method, the
 *  path and the query in `readKey`'s form, so another query value, another parameter, another
 *  route or another row still fails. A recording answers only what one run sent, so a read the
 *  page sends only at some speeds has no recorded answer. */
export interface KnownMiss {
  readonly project: string;
  readonly row: string;
  readonly read: string;
}

/** A file's known misses, which it passes as `test.use({ abortsUnanswered })`. An object, not an
 *  array, because Playwright reads an array given to `use` as a value and its fixture options. */
export interface KnownMisses {
  readonly entries: readonly KnownMiss[];
}

export function knownMisses(...entries: KnownMiss[]): KnownMisses {
  return { entries };
}

const uuidPattern = /[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/gi;

/** `GET /path?a=1&b=2`: the query's pairs sorted, values written as the page sent them, and each
 *  minted id (a UUID) written `{uuid}`, since a run mints new ones. */
export function readKey(method: string, url: string): string {
  const parsed = new URL(url);
  const pairs = parsed.search
    .slice(1)
    .split("&")
    .filter((pair) => pair !== "")
    .sort();
  const query = pairs.length === 0 ? "" : `?${pairs.join("&")}`;
  return `${method.toUpperCase()} ${parsed.pathname}${query}`.replace(uuidPattern, "{uuid}");
}

export interface SentRead {
  readonly method: string;
  readonly url: string;
}

/** The reads of `sent` that no entry of `known` names for this project and row. */
export function unknownMisses(
  sent: readonly SentRead[],
  known: KnownMisses,
  project: string,
  row: string
): SentRead[] {
  const allowed = new Set(
    known.entries
      .filter((miss) => miss.project === project && miss.row === row)
      .map((miss) => miss.read)
  );
  return sent.filter(({ method, url }) => !allowed.has(readKey(method, url)));
}
