import { describe, expect, test } from "bun:test";
import type { AskRead } from "@legion/contracts";
import {
  FIRST_NAME,
  PROJECT,
  QUESTION,
  REWORDED,
  SESSION,
  useAskRefStack,
} from "../../test/ask-ref-live-fixture";
import { useDispatchCliDirectories } from "../../test/dispatch-cli-live";
import { dispatchStackEnabled } from "../../test/dispatch-stack";

const directories = useDispatchCliDirectories();

describe.skipIf(!dispatchStackEnabled)("ask reference edits through Dispatch", () => {
  const { addRef, asPerson, ask, cli, createIssue, editQuestionFile, expectAsk, picture, runAs } =
    useAskRefStack(directories);

  test("question-file alone keeps the stored Ref line and its artifact edge", async () => {
    const { key } = await createIssue(PROJECT, "Keep a route reference");
    const ref = await addRef(key, FIRST_NAME);
    const id = await ask(key, QUESTION, "--ref", ref);
    await expectAsk(key, id, `${QUESTION}\n\nRef: ${ref}`, [ref]);

    await editQuestionFile(key, id, REWORDED);

    await expectAsk(key, id, `${REWORDED}\n\nRef: ${ref}`, [ref]);
  }, 5_000);

  test("--ref replaces the stored Ref line and its artifact edge", async () => {
    const { key } = await createIssue(PROJECT, "Change a route reference");
    const first = await addRef(key, FIRST_NAME);
    const other = await createIssue(PROJECT, "Notes for the southern route");
    const second = await addRef(other.key, "southern-route.md");
    const id = await ask(key, QUESTION, "--ref", first);
    await expectAsk(key, id, `${QUESTION}\n\nRef: ${first}`, [first]);

    await cli("edit-ask", "--ask", id, "--ref", second);

    await expectAsk(key, id, `${QUESTION}\n\nRef: ${second}`, [second]);
  }, 5_000);

  test("an explicit reword and replacement still leave the Ref line removable", async () => {
    const { key } = await createIssue(PROJECT, "Reword and change a route reference");
    const first = await addRef(key, FIRST_NAME);
    const second = await addRef(key, "southern-route.md");
    const id = await ask(key, QUESTION, "--ref", first);

    await cli("edit-ask", "--ask", id, "--question", REWORDED, "--ref", second);
    await expectAsk(key, id, `${REWORDED}\n\nRef: ${second}`, [second]);

    await cli("edit-ask", "--ask", id, "--clear-ref");
    await expectAsk(key, id, REWORDED, []);
  }, 5_000);

  test("changing choices and a reference together updates both", async () => {
    const { key } = await createIssue(PROJECT, "Update choices and a reference in one edit");
    const first = await addRef(key, FIRST_NAME);
    const second = await addRef(key, "southern-route.md");
    const id = await ask(key, QUESTION, "--ref", first, "--option", "Ridge");

    await cli("edit-ask", "--ask", id, "--ref", second, "--option", "River");
    await expectAsk(key, id, `${QUESTION}\n\nRef: ${second}`, [second]);
    expect((await asPerson<AskRead>("GET", `/api/v1/asks/${id}`)).ask.options).toMatchObject([
      { label: "River" },
    ]);

    await cli("edit-ask", "--ask", id, "--clear-ref", "--option", "Trail");
    await expectAsk(key, id, QUESTION, []);
    expect((await asPerson<AskRead>("GET", `/api/v1/asks/${id}`)).ask.options).toMatchObject([
      { label: "Trail" },
    ]);
  }, 5_000);

  test("--clear-ref removes the attached reference and keeps an authored Ref line", async () => {
    const { key } = await createIssue(PROJECT, "Clear a route reference");
    const attached = await addRef(key, FIRST_NAME);
    const manual = await addRef(key, "southern-route.md");
    const authored = `${QUESTION}\n\nRef: ${manual}`;
    const id = await ask(key, authored, "--ref", attached);
    await expectAsk(key, id, `${authored}\n\nRef: ${attached}`, [manual, attached]);

    await cli("edit-ask", "--ask", id, "--clear-ref");

    await expectAsk(key, id, authored, [manual]);
  }, 5_000);

  test("clearing an attached reference preserves the same Ref line written by the author", async () => {
    const { key } = await createIssue(PROJECT, "Clear a reference already present in the text");
    const ref = await addRef(key, FIRST_NAME);
    const authored = `${QUESTION}\n\nRef: ${ref}`;
    const id = await ask(key, authored, "--ref", ref);
    await expectAsk(key, id, authored, [ref]);

    await cli("edit-ask", "--ask", id, "--question", REWORDED);
    await expectAsk(key, id, `${REWORDED}\n\nRef: ${ref}`, [ref]);
    await cli("edit-ask", "--ask", id, "--question", authored);
    await expectAsk(key, id, authored, [ref]);

    await cli("edit-ask", "--ask", id, "--clear-ref");

    await expectAsk(key, id, authored, [ref]);

    await editQuestionFile(key, id, REWORDED);
    await expectAsk(key, id, REWORDED, []);
  }, 5_000);

  test("edit-ask refuses --ref together with --clear-ref", async () => {
    const { key } = await createIssue(PROJECT, "Reject two ways to edit the reference");
    const ref = await addRef(key, FIRST_NAME);
    const other = await addRef(key, "southern-route.md");
    const id = await ask(key, QUESTION, "--ref", ref);
    await expectAsk(key, id, `${QUESTION}\n\nRef: ${ref}`, [ref]);

    const run = await runAs(SESSION, "edit-ask", ["--ask", id, "--ref", other, "--clear-ref"]);
    const output = run.stdout + run.stderr;
    expect(run.code, output).not.toBe(0);
    await expectAsk(key, id, `${QUESTION}\n\nRef: ${ref}`, [ref]);
  }, 5_000);

  test("--image replaces the pictures, --clear-images removes them, and a later --ref leaves them removed", async () => {
    const { key } = await createIssue(PROJECT, "Replace and clear route pictures");
    const ref = await addRef(key, FIRST_NAME);
    const other = await addRef(key, "southern-route.md");
    const north = await picture(key, "north.png");
    const south = await picture(key, "south.png");
    const northRef = `dispatch://${key}/artifact/north-png`;
    const southRef = `dispatch://${key}/artifact/south-png`;
    const id = await ask(key, QUESTION, "--ref", ref, "--image", north);
    await expectAsk(key, id, `${QUESTION}\n\nRef: ${ref}\n\n![north.png](${northRef}@v1)`, [
      ref,
      northRef,
    ]);

    await cli("edit-ask", "--ask", id, "--image", south);
    await expectAsk(key, id, `${QUESTION}\n\nRef: ${ref}\n\n![south.png](${southRef}@v1)`, [
      ref,
      southRef,
    ]);

    await cli("edit-ask", "--ask", id, "--question", REWORDED, "--image", north);
    await expectAsk(key, id, `${REWORDED}\n\nRef: ${ref}\n\n![north.png](${northRef}@v2)`, [
      ref,
      northRef,
    ]);

    await cli("edit-ask", "--ask", id, "--clear-images");
    await expectAsk(key, id, `${REWORDED}\n\nRef: ${ref}`, [ref]);

    await cli("edit-ask", "--ask", id, "--ref", other);
    await expectAsk(key, id, `${REWORDED}\n\nRef: ${other}`, [other]);
  }, 5_000);
});
