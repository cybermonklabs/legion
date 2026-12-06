/** @stack real a role's holder is the fake Envoy's registration, which Dispatch's states read lists
 *  for `role=T`, and each change of holder must reach the open page on the page's own poll */
import { boxSession, setLiveSessions } from "./agents";
import { createComment, createIssue, createProject } from "./api";
import { expandedComment, RENDERED_BODY } from "./reference-surfaces";
import { settledState } from "./settled";
import { expect, test } from "./test";
import { asUser } from "./users";
import {
  describeReads,
  failureSince,
  moveClockUntil,
  recordWireReads,
  STATES,
  someAnswers,
  type WireRead,
} from "./wire-reads";

// c-role-states (dispatch://INFRA-8052, the Verification document): a page that draws a
// `dispatch://role/T` reference reads that role's holder through the states read, by `role=T`
// alone, and follows each change of holder - none, A, then B in A's place, then none again -
// within 25 s of the change, on the page's own clock (`moveClockUntil`).
//
// What each drawing is follows `reference-target.ts`'s rule: a role a listed session holds reads
// as its token, linked to `/agents?role=T`; a role no listed session holds, which no collaborator
// of the issue records either, reads as the words its writer wrote, marked missing
// (`data-dispatch-missing`) and linked nowhere.

/** T: a role token no session holds when the row starts. */
const ROLE = "e2e-on-call-reviewer";
/** Each drawing's deadline from its change, the check's 25 s, on the page's clock. */
const DEADLINE_MS = 25_000;
/** How far the row moves the page's clock between two looks: a third of the shell's 15 s poll,
 *  so a drawing is read at most this late, and a poll's change lands well inside the deadline. */
const STEP_MS = 5_000;

const holderA = boxSession("role-holder-a", "First holder", { roles: [ROLE] });
const holderB = boxSession("role-holder-b", "Second holder", { roles: [ROLE] });

// SLOW(>=2s): one issue page loaded, and three changes of the role's holder, each followed on the
// page's clock until the drawing shows it.
test("a role reference reads its holder by role through the states read, and follows the holder from none to A, to B and back to none", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Who reviews on call" });
  // A person writes it, so no session is drawn by its author and the states read names the role
  // alone.
  const comment = await createComment(issue.key, { body: `Ask dispatch://role/${ROLE} to look.` });
  await setLiveSessions([]);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.clock.install();
    const reads = await recordWireReads(page);
    await page.goto(`/issues/${issue.key}/conversation`);
    const body = (await expandedComment(page, comment.id)).locator(RENDERED_BODY).first();
    const held = body.getByRole("link", { exact: true, name: ROLE });
    const unheld = body.locator(`a[data-dispatch-missing="dispatch://role/${ROLE}"]`);
    const drawing = () =>
      settledState(`the dispatch://role/${ROLE} reference`, [
        ["held", held],
        ["no holder", unheld],
      ]);
    /** The sessions an answer lists as holding `ROLE`, from the body the page was handed. */
    const holdersIn = async (read: WireRead): Promise<string[]> => {
      const answer = (await reads.body(read)) as {
        items: { roles: string[] | null; session_id: string }[];
      };
      return answer.items
        .filter((row) => row.roles?.includes(ROLE) === true)
        .map((row) => row.session_id);
    };

    // (1) No session holds T: the reference reads as written, and every states read names the
    // role alone - no id stands for it.
    await reads.waitForAnswers(STATES, 1, 0, "step 1: the page's states reads");
    await reads.settle([STATES]);
    expect(await drawing(), "step 1: the reference with no holder").toBe("no holder");
    await expect(unheld).toHaveText(`dispatch://role/${ROLE}`);
    const first = someAnswers(reads.sent(STATES), "step 1: the page's states reads");
    console.log(`c-role-states step 1:\n${describeReads(first)}`);
    for (const read of first) {
      expect(read.url.searchParams.getAll("role"), `step 1: ${describeReads([read])}`).toContain(
        ROLE
      );
      expect(read.url.searchParams.getAll("id"), `step 1: ${describeReads([read])}`).toEqual([]);
    }

    // (2) A takes T up: the reference reads as a held role.
    const takenUp = reads.mark();
    await setLiveSessions([holderA]);
    await moveClockUntil(
      page,
      reads,
      {
        failure: failureSince(reads, {
          change: takenUp,
          pathname: STATES,
          step: "step 2: the reference is not drawn as a held role",
          withinMs: DEADLINE_MS,
        }),
        pathnames: [STATES],
        stepMs: STEP_MS,
        withinMs: DEADLINE_MS,
      },
      async () => (await drawing()) === "held"
    );
    await expect(held).toHaveAttribute("href", `/agents?role=${ROLE}`);
    const afterA = someAnswers(reads.answers(STATES, takenUp), "step 2: the states reads");
    console.log(`c-role-states step 2:\n${describeReads(afterA)}`);

    // (3) A leaves and B holds T: still held, and the answer the page drew it from names B.
    const replaced = reads.mark();
    await setLiveSessions([holderB]);
    await moveClockUntil(
      page,
      reads,
      {
        failure: failureSince(reads, {
          change: replaced,
          pathname: STATES,
          step: "step 3: no states answer names B as the holder",
          withinMs: DEADLINE_MS,
        }),
        pathnames: [STATES],
        stepMs: STEP_MS,
        withinMs: DEADLINE_MS,
      },
      async () => {
        const latest = reads.answers(STATES, replaced).at(-1);
        if (latest === undefined) return false;
        return (await holdersIn(latest)).join() === holderB.session_id;
      }
    );
    const afterB = reads.answers(STATES, replaced);
    console.log(`c-role-states step 3:\n${describeReads(afterB)}`);
    const latest = afterB.at(-1);
    if (latest === undefined) throw new Error("UNKNOWN: step 3: no states answer was recorded");
    expect(await holdersIn(latest), `step 3: ${describeReads([latest])}`).toEqual([
      holderB.session_id,
    ]);
    expect(await drawing(), "step 3: the reference while B holds the role").toBe("held");

    // (4) B leaves: the reference reads as written again.
    const left = reads.mark();
    await setLiveSessions([]);
    await moveClockUntil(
      page,
      reads,
      {
        failure: failureSince(reads, {
          change: left,
          pathname: STATES,
          step: "step 4: the reference is not drawn again as a role with no holder",
          withinMs: DEADLINE_MS,
        }),
        pathnames: [STATES],
        stepMs: STEP_MS,
        withinMs: DEADLINE_MS,
      },
      async () => (await drawing()) === "no holder"
    );
    console.log(`c-role-states step 4:\n${describeReads(reads.answers(STATES, left))}`);
    await expect(held).toHaveCount(0);
  } finally {
    await alice.close();
  }
});
