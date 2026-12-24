import { createComment, createIssue, createProject, patchIssue } from "./api";

const agent = {
  actor: { id: "e2e-hover-agent", kind: "session" as const },
  as: "agent" as const,
};

export async function seedReference(): Promise<{
  commentId: string;
  source: string;
  target: string;
}> {
  await createProject({ key: "CORE", name: "Core" });
  const target = await createIssue({
    project: "CORE",
    spec: "The target's spec explains what hovering should reveal about it.",
    title: "Hover target",
  });
  await patchIssue(target.key, { labels: ["ui"], priority: 1, status: "todo" });
  const source = await createIssue({ project: "CORE", title: "Hover source" });
  const comment = await createComment(
    source.key,
    { body: `See dispatch://${target.key} for context.` },
    agent
  );
  return { commentId: comment.id, source: source.key, target: target.key };
}
