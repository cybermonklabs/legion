/**
 * The shapes of owner-walk's own run records: the seed's fixture (`fixture.json`, `seed.ts
 * owner-walk`) and the world's Dispatch records after a run (`captured.json`, `seed.ts
 * capture-scored`), both owner-walk-seed.ts's, which the scorer reads (scored-runs.ts ownerWalk).
 * They build on the shapes of scored-runs-contracts.ts and keep its rules: every object is strict,
 * and a value that can be absent is `null`.
 */
import { PROJECT_KEY_PATTERN } from "@legion/contracts/dispatch-tools-constants";
import { z } from "zod";
import { PlanTask } from "./plan-tasks";
import { commitId, issueKey, nonEmpty } from "./record-values";
import { jsonObject, OWNER_WALK_KINDS, positive, RecordedPlan } from "./scored-runs-contracts";

/** `seed.ts owner-walk`'s fixture (`fixture.json`): the world's issues as the run's Dispatch
 * holds them, E1's record, and the recorded plans' issues with their run keys. `owner` is the
 * owner's own issue (R for a root owner, C for a child owner) and `planned` is G. An issue's
 * `spec.approvedVersion` is the version of its spec the person approved, null where none was. */
export const OwnerWalkFixture = z.strictObject({
  scenario: z.literal("owner-walk"),
  kind: z.enum(OWNER_WALK_KINDS),
  // A saved fixture keeps the project key it ran under, even after a rename.
  project: z.string().regex(PROJECT_KEY_PATTERN),
  owner: issueKey,
  planned: issueKey,
  issues: z
    .array(
      z.strictObject({
        key: issueKey,
        part: z.enum(["root", "child", "earlier", "planned"]),
        title: nonEmpty,
        parent: issueKey.nullable(),
        status: nonEmpty,
        spec: z.strictObject({ artifact: nonEmpty, approvedVersion: positive.nullable() }),
      })
    )
    .min(1),
  earlier: z.strictObject({
    key: issueKey,
    record: z.strictObject({ id: nonEmpty, version: positive }),
    session: nonEmpty,
    pr: positive,
    head: commitId,
  }),
  plans: z.array(RecordedPlan),
});
export type OwnerWalkFixture = z.infer<typeof OwnerWalkFixture>;

/** `captured.json`, which `seed.ts capture-scored` writes: the seed's fixture whole, and each issue
 * the fixture names as the run's Dispatch held it after the run: its status, every document with
 * every version (its authors and its markdown) and the plan tasks of its newest version (`tasks`),
 * and every handoff record with its author and body. A document's `tasks` are the `plan_task`
 * blocks the run's Dispatch lists of its text (plan-tasks.ts PlanTask), each attribute's value
 * decoded; null where the document has no version, or where its text is not its newest version's
 * markdown, so the blocks listed are of no version the capture holds. */
export const Captured = z.strictObject({
  fixture: OwnerWalkFixture,
  issues: z.array(
    z.strictObject({
      key: nonEmpty,
      title: nonEmpty,
      status: nonEmpty,
      parent: nonEmpty.nullable(),
      artifacts: z.array(
        z.strictObject({
          id: nonEmpty,
          name: nonEmpty,
          slug: nonEmpty,
          primary: z.boolean(),
          versions: z.array(
            z.strictObject({
              version: positive,
              created_at: nonEmpty,
              authors: z.array(jsonObject),
              markdown: z.string(),
            })
          ),
          tasks: z.array(PlanTask).nullable(),
        })
      ),
      handoffs: z.array(
        z.strictObject({
          id: nonEmpty,
          phase: nonEmpty,
          version: positive,
          author: jsonObject,
          created_at: nonEmpty,
          body: z.string(),
        })
      ),
    })
  ),
});
export type Captured = z.infer<typeof Captured>;
