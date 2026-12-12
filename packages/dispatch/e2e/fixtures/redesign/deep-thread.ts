import { createComment } from "../../api";

export const TEXT_THREAD_LEVELS = 34;

/** One anchored root and 33 successive immediate replies; never 34 issue posts. */
export async function seedDeepThread(key: string, artifact: string, quote: string) {
  const root = await createComment(key, {
    anchor: { artifact, quote },
    body: "Amber thread level 1.",
  });
  const entries = [root];
  for (let level = 2; level <= TEXT_THREAD_LEVELS; level += 1) {
    const parent = entries.at(-1);
    if (parent === undefined) throw new Error("deep thread lost its immediate parent");
    entries.push(
      await createComment(key, { body: `Amber thread level ${level}.`, reply_to: parent.id })
    );
  }
  return { entries, key, quote, root };
}
