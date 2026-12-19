/** The one reference the hover-preview rows read: a comment on one issue naming another.
 *
 *  `hover-preview.e2e.ts`, which holds the phone row the `iphone` project runs, seeds it here;
 *  the stubbed rows of `hover-preview.stub.e2e.ts` read the same scene from the builders, whose
 *  state makes it on the real server (`e2e/stub/answers/states/hover-preview.ts`).
 */
import { createComment, createIssue, createProject, patchIssue } from "./api";

const agent = {
  actor: { id: "e2e-hover-agent", kind: "session" as const },
  as: "agent" as const,
};

export async function seedReference(): Promise<{ source: string; target: string }> {
  await createProject({ key: "CORE", name: "Core" });
  const target = await createIssue({
    project: "CORE",
    spec: "The target's spec explains what hovering should reveal about it.",
    title: "Hover target",
  });
  await patchIssue(target.key, { labels: ["ui"], priority: 1, status: "todo" });
  const source = await createIssue({ project: "CORE", title: "Hover source" });
  await createComment(source.key, { body: `See dispatch://${target.key} for context.` }, agent);
  return { source: source.key, target: target.key };
}
