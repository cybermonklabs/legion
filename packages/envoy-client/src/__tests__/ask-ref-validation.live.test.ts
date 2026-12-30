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

describe.skipIf(!dispatchStackEnabled)(
  "ask reference and create validation through Dispatch",
  () => {
    const {
      addRef,
      asPerson,
      ask,
      askV1,
      cli,
      createIssue,
      editQuestionFile,
      expectAsk,
      picture,
      runAs,
    } = useAskRefStack(directories);

    test.each([
      ["without a picture", false],
      ["before a pinned picture", true],
    ] as const)(
      "--clear-ref preserves an authored terminal Ref %s until a question-only edit removes it",
      async (placement, withPicture) => {
        const { key } = await createIssue(PROJECT, `Edit an authored route reference ${placement}`);
        const ref = await addRef(key, FIRST_NAME);
        const authored = `${QUESTION}\n\nRef: ${ref}`;
        const image = withPicture ? await picture(key, "ridge.png") : undefined;
        const imageRef = `dispatch://${key}/artifact/ridge-png`;
        const suffix = withPicture ? `\n\n![ridge.png](${imageRef}@v1)` : "";
        const retained = withPicture ? [imageRef] : [];
        const id = await ask(key, authored, ...(image === undefined ? [] : ["--image", image]));
        const before = await expectAsk(key, id, authored + suffix, [ref, ...retained]);

        await cli("edit-ask", "--ask", id, "--clear-ref");

        const cleared = await expectAsk(key, id, authored + suffix, [ref, ...retained]);
        expect(cleared.mentions).toEqual(before.mentions);

        await editQuestionFile(key, id, REWORDED);

        await expectAsk(key, id, REWORDED + suffix, retained);
      },
      5_000
    );

    test("a first reword removes an authored footer and keeps the pictured ask's upload", async () => {
      const { key } = await createIssue(PROJECT, "Replace a question with an authored reference");
      const ref = await addRef(key, FIRST_NAME);
      const image = await picture(key, "trail.png");
      const pictureRef = `dispatch://${key}/artifact/trail-png`;
      const suffix = `\n\n![trail.png](${pictureRef}@v1)`;
      const authored = `${QUESTION}\n\nRef: ${ref}`;
      const id = await ask(key, authored, "--image", image);
      await expectAsk(key, id, authored + suffix, [ref, pictureRef]);

      await editQuestionFile(key, id, REWORDED);
      await expectAsk(key, id, REWORDED + suffix, [pictureRef]);
    }, 5_000);

    test.each([
      ["replacing the question", false],
      ["clearing the attachment", true],
    ] as const)(
      "a reference typed while rewording a legacy ask stays authored when %s",
      async (operation, clear) => {
        const { key } = await createIssue(PROJECT, `Edit a legacy route question by ${operation}`);
        const ref = await addRef(key, FIRST_NAME);
        const id = await askV1(key, QUESTION);
        await expectAsk(key, id, QUESTION, []);
        const authored = `${QUESTION}\n\nRef: ${ref}`;
        await editQuestionFile(key, id, authored);
        await expectAsk(key, id, authored, [ref]);

        if (clear) {
          await cli("edit-ask", "--ask", id, "--clear-ref");
          await expectAsk(key, id, authored, [ref]);
        } else {
          await editQuestionFile(key, id, REWORDED);
          await expectAsk(key, id, REWORDED, []);
        }
      },
      5_000
    );

    test.each([
      ["live", []],
      ["online dry-run", ["--dry-run"]],
    ] as const)(
      "%s ask refuses duplicate labels before storing a picture or an ask",
      async (mode, flags) => {
        const { key, primary_artifact_id } = await createIssue(
          PROJECT,
          `Refuse duplicate route choices in ${mode}`
        );
        const image = await picture(key, "duplicate-labels.png");
        const seed = await ask(key, "Is the river crossing open?");
        const inventory = async () => {
          const [asks, artifacts] = await Promise.all([
            asPerson<AskRead["ask"][]>("GET", `/api/v1/issues/${key}/asks?state=all`),
            asPerson<{ id: string }[]>(
              "GET",
              `/api/v1/issues/${key}/artifacts?include_deleted=true`
            ),
          ]);
          return { asks, artifacts };
        };
        const before = await inventory();
        expect(before.asks.map(({ id }) => id)).toEqual([seed]);
        expect(before.artifacts.map(({ id }) => id)).toEqual([primary_artifact_id]);

        const run = await runAs(SESSION, "ask", [
          "--issue",
          key,
          "--question",
          QUESTION,
          "--options-json",
          JSON.stringify([{ label: "Yes" }, { label: "Yes" }]),
          "--image",
          image,
          ...flags,
        ]);
        const after = await inventory();
        const output = run.stdout + run.stderr;
        expect(run.code, output).not.toBe(0);
        expect(output).toMatch(/\bINVALID_ASK\b/);
        expect(after.asks, `ask inventory after refusal: ${output}`).toEqual(before.asks);
        expect(after.artifacts, `artifact inventory after refusal: ${output}`).toEqual(
          before.artifacts
        );
      },
      5_000
    );
  }
);
