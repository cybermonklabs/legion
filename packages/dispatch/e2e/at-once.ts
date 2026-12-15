/**
 * Walks a row's pages side by side, each in a page of its own, for a row whose pages owe nothing
 * to each other's order: the parse-count walks (`e2e/parse-count.e2e.ts`) and the count-mark
 * readings (`e2e/count-mark.e2e.ts`).
 *
 * Every page runs to its own end, a failed one too, before either function here answers or
 * throws. A walk that gave up at its first failure would leave the other pages working while the
 * row closes their context under them, and what those pages then failed with would name the
 * close rather than what they found. So the row's failure is whatever each failed page threw, in
 * the pages' order: the one error itself where one page failed, and one error holding every
 * failed page's message where more did. Each page names itself in what it throws, as a serial
 * walk's step does, since the failure no longer stops the walk at the page that failed.
 */

/** Runs `run` over every item of `items`, at most `atOnce` of them at a time, and answers what
 *  each answered, in the items' order, once every one has ended; throws as the head says. */
export async function eachAtOnce<Item, Value>(
  items: readonly Item[],
  atOnce: number,
  run: (item: Item) => Promise<Value>
): Promise<Value[]> {
  const ended: PromiseSettledResult<Value>[] = [];
  let next = 0;
  await Promise.all(
    Array.from({ length: Math.min(atOnce, items.length) }, async () => {
      for (let at = next++; at < items.length; at = next++) {
        try {
          ended[at] = { status: "fulfilled", value: await run(items[at] as Item) };
        } catch (reason) {
          ended[at] = { reason, status: "rejected" };
        }
      }
    })
  );
  return valuesOf(ended);
}

/** Waits for every one of `running`, each already started, to end, and answers what each
 *  answered, in order; throws as the head says. */
export async function allEnded<Values extends readonly unknown[] | []>(
  running: {
    readonly [At in keyof Values]: Promise<Values[At]>;
  }
): Promise<Values> {
  return valuesOf(await Promise.allSettled(running)) as unknown as Values;
}

/** The values of `ended`, in order, or the failure the head describes. */
function valuesOf<Value>(ended: readonly PromiseSettledResult<Value>[]): Value[] {
  const failed = ended.flatMap((one) => (one.status === "rejected" ? [one.reason] : []));
  if (failed.length === 1) throw failed[0];
  if (failed.length > 1) {
    const said = failed.map((reason) =>
      reason instanceof Error ? reason.message : String(reason)
    );
    throw new Error(`${failed.length} of ${ended.length} failed:\n\n${said.join("\n\n")}`, {
      cause: failed[0],
    });
  }
  return ended.map((one) => (one as PromiseFulfilledResult<Value>).value);
}
