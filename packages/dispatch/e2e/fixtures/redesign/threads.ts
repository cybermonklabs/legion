import { createComment, createIssueArtifact, editArtifact, resolveComment } from "../../api";

/** Resolved, unresolved and orphaned document threads, each with a whole reply. */
export async function seedThreads(key: string) {
  const artifact = await createIssueArtifact(key, {
    content:
      "# Synthetic notes\n\nAmber unresolved words.\n\nBirch resolved words.\n\nCedar removed words.\n",
    name: "thread-notes.md",
  });
  const roots = [];
  for (const [state, quote] of [
    ["unresolved", "Amber unresolved words."],
    ["resolved", "Birch resolved words."],
    ["orphaned", "Cedar removed words."],
  ] as const) {
    const root = await createComment(key, {
      anchor: { artifact: artifact.artifact.id, quote },
      body: `Synthetic ${state} thread.`,
    });
    const reply = await createComment(key, { body: `Whole ${state} reply.`, reply_to: root.id });
    if (state === "resolved") await resolveComment(root.id);
    roots.push({ quote, reply, root, state });
  }
  await editArtifact(artifact.artifact.id, {
    ops: [{ find: "Cedar removed words.", op: "replace", with: "Dune replacement words." }],
  });
  return { artifact: artifact.artifact, key, roots };
}
