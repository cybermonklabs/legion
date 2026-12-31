import { describe, expect, test } from "bun:test";
import type { AskRead } from "@legion/contracts";
import {
  FIRST_NAME,
  PROJECT,
  QUESTION,
  SESSION,
  useAskRefStack,
} from "../../test/ask-ref-live-fixture";
import { useDispatchCliDirectories } from "../../test/dispatch-cli-live";
import { dispatchStackEnabled } from "../../test/dispatch-stack";

const directories = useDispatchCliDirectories();

describe.skipIf(!dispatchStackEnabled)("ask length and picture addresses through Dispatch", () => {
  const {
    addRef,
    asPerson,
    ask,
    createIssue,
    expectAsk,
    picture,
    readArtifacts,
    retireDocument,
    runAs,
  } = useAskRefStack(directories);

  test("941 authored UTF-16 units fit with a reference that takes the stored question past 1000", async () => {
    const { key } = await createIssue(PROJECT, "Fit a question with a long route reference");
    const ref = await addRef(key, FIRST_NAME);
    const question = `${"x".repeat(938)}😀?`;
    const stored = `${question}\n\nRef: ${ref}`;
    expect(question).toHaveLength(941);
    expect(stored.length).toBeGreaterThan(1000);

    const id = await ask(key, question, "--ref", ref);

    await expectAsk(key, id, stored, [ref]);
  }, 5_000);

  test("967 authored UTF-16 units fit with two uploaded pictures", async () => {
    const { key } = await createIssue(PROJECT, "Fit a question with two route pictures");
    const north = await picture(key, "northern-ridge-at-sunset.png");
    const south = await picture(key, "southern-ridge-at-sunrise.png");
    const question = `${"x".repeat(964)}😀?`;
    const pictures = [
      `![northern-ridge-at-sunset.png](dispatch://${key}/artifact/northern-ridge-at-sunset-png@v1)`,
      `![southern-ridge-at-sunrise.png](dispatch://${key}/artifact/southern-ridge-at-sunrise-png@v1)`,
    ];
    const stored = `${question}\n\n${pictures.join("\n")}`;
    expect(question).toHaveLength(967);
    expect(stored.length).toBeGreaterThan(1000);

    const id = await ask(key, question, "--image", north, "--image", south);

    expect((await asPerson<AskRead>("GET", `/api/v1/asks/${id}`)).ask.question).toBe(stored);
    expect((await readArtifacts(key)).filter((row) => row.name.endsWith(".png"))).toMatchObject([
      { name: "northern-ridge-at-sunset.png", versions: [{ number: 1, mime: "image/png" }] },
      { name: "southern-ridge-at-sunrise.png", versions: [{ number: 1, mime: "image/png" }] },
    ]);
  }, 5_000);

  test("the API accepts a 1000-unit raw question with a ref and refuses 1001 units", async () => {
    const { key } = await createIssue(PROJECT, "Measure a raw API question with a ref");
    const ref = await addRef(key, FIRST_NAME);
    const question = `${"x".repeat(998)}😀`;
    const { id } = await asPerson<{ id: string }>("POST", `/api/v1/issues/${key}/asks`, {
      question,
      ref,
    });
    await expectAsk(key, id, `${question}\n\nRef: ${ref}`, [ref]);

    await expect(
      asPerson("POST", `/api/v1/issues/${key}/asks`, {
        question: `${question}?`,
        ref,
      })
    ).rejects.toThrow("CAP_EXCEEDED");
  }, 5_000);

  test("the API applies the UTF-16 cap to authored_question when question is shorter", async () => {
    const { key } = await createIssue(
      PROJECT,
      "Refuse overlong authored text in a compatible request"
    );
    const ref = await addRef(key, FIRST_NAME);

    await expect(
      asPerson("POST", `/api/v1/issues/${key}/asks`, {
        question: `${QUESTION}\n\nRef: ${ref}`,
        authored_question: `${"x".repeat(999)}😀`,
        ref,
      })
    ).rejects.toThrow("CAP_EXCEEDED");
  }, 5_000);

  test("1000 authored UTF-16 units fit and a refused 1001-unit ask stores no picture or version", async () => {
    const { key } = await createIssue(PROJECT, "Refuse a question before uploading pictures");
    const existing = await picture(key, "existing.png");
    const fresh = await picture(key, "fresh.png");
    const atLimit = `${"x".repeat(998)}😀`;
    expect(atLimit).toHaveLength(1000);
    const id = await ask(key, atLimit);
    await expectAsk(key, id, atLimit, []);
    await ask(key, QUESTION, "--image", existing);
    const before = await readArtifacts(key);
    expect(before.filter((row) => row.name.endsWith(".png"))).toMatchObject([
      { name: "existing.png", versions: [{ number: 1, mime: "image/png" }] },
    ]);
    const listAsks = () =>
      asPerson<AskRead["ask"][]>("GET", `/api/v1/issues/${key}/asks?state=all`);
    const asksBefore = await listAsks();
    expect(asksBefore.map(({ question }) => question)).toContain(atLimit);
    const overLimit = `${atLimit}?`;
    expect(overLimit).toHaveLength(1001);

    for (const flags of [[], ["--dry-run"]]) {
      const run = await runAs(SESSION, "ask", [
        "--issue",
        key,
        "--question",
        overLimit,
        "--image",
        existing,
        "--image",
        fresh,
        ...flags,
      ]);
      const output = run.stdout + run.stderr;
      expect(run.code, output).not.toBe(0);
      expect(output).toMatch(/1,?001/);
      expect(await listAsks()).toEqual(asksBefore);
      expect(await readArtifacts(key)).toEqual(before);
    }
  }, 5_000);

  test.each([
    ["live", []],
    ["dry-run", ["--dry-run"]],
  ] as const)(
    "%s ask refuses the combined 32000-unit overflow before storing pictures or an ask",
    async (mode, flags) => {
      const { key } = await createIssue(
        PROJECT,
        `Refuse combined wording with pictures in ${mode}`
      );
      const existing = await picture(key, "existing.png");
      const fresh = await picture(key, "fresh.png");
      const question = `${"x".repeat(964)}😀?`;
      const label = "Yes";
      const paddedLabel = `${"\u00a0".repeat(64)}${label}\t`;
      const description = "x".repeat(31_030);
      expect(question).toHaveLength(967);
      expect(question.length + label.length + description.length).toBe(32_000);

      const existingMarkdown = `\n\n![existing.png](dispatch://${key}/artifact/existing-png@v1)`;
      const fittingDescription = description.slice(0, -existingMarkdown.length);
      const seed = await ask(
        key,
        question,
        "--options-json",
        JSON.stringify([{ label: paddedLabel, description: fittingDescription }]),
        "--image",
        existing
      );
      const listAsks = () =>
        asPerson<AskRead["ask"][]>("GET", `/api/v1/issues/${key}/asks?state=all`);
      const asksBefore = await listAsks();
      expect(asksBefore).toHaveLength(1);
      expect(asksBefore[0]).toMatchObject({
        id: seed,
        question: `${question}${existingMarkdown}`,
        options: [{ label, description: fittingDescription }],
      });
      const artifactsBefore = await readArtifacts(key);
      expect(artifactsBefore.filter((row) => row.name.endsWith(".png"))).toEqual([
        {
          id: expect.any(String),
          name: "existing.png",
          deleted_at: null,
          versions: [{ number: 1, mime: "image/png" }],
        },
      ]);

      const run = await runAs(SESSION, "ask", [
        "--issue",
        key,
        "--question",
        question,
        "--options-json",
        JSON.stringify([{ label, description }]),
        "--image",
        existing,
        "--image",
        fresh,
        ...flags,
      ]);
      const artifactsAfter = await readArtifacts(key);
      const asksAfter = await listAsks();
      const output = run.stdout + run.stderr;
      expect(run.code, output).not.toBe(0);
      expect(output).toContain("CAP_EXCEEDED");
      expect(artifactsAfter).toEqual(artifactsBefore);
      expect(asksAfter).toEqual(asksBefore);

      const near = await runAs(SESSION, "ask", [
        "--issue",
        key,
        "--question",
        question,
        "--options-json",
        JSON.stringify([{ label, description: `${fittingDescription}x` }]),
        "--image",
        existing,
        ...flags,
      ]);
      const nearOutput = near.stdout + near.stderr;
      expect(await readArtifacts(key), nearOutput).toEqual(artifactsBefore);
      expect(await listAsks(), nearOutput).toEqual(asksBefore);
      expect(near.code, nearOutput).not.toBe(0);
      expect(nearOutput).toMatch(/CAP_EXCEEDED.*32001/s);
    },
    5_000
  );

  test("a question at the combined limit that shows the address its picture's upload gets is taken, and one that shows an earlier version is refused before any upload", async () => {
    const { key } = await createIssue(PROJECT, "Show a picture's planned address at the limit");
    const ridge = await picture(key, "ridge.png");
    await ask(key, QUESTION, "--image", ridge);
    const showing = (version: number) =>
      `Which ridge? ![ridge.png](dispatch://${key}/artifact/ridge-png@v${version})`;
    const label = "Yes";
    const options = JSON.stringify([
      { label, description: "x".repeat(32_000 - showing(2).length - label.length) },
    ]);
    const listAsks = () =>
      asPerson<AskRead["ask"][]>("GET", `/api/v1/issues/${key}/asks?state=all`);
    const artifactsBefore = await readArtifacts(key);
    const asksBefore = await listAsks();
    expect(artifactsBefore.filter((row) => row.name.endsWith(".png"))).toMatchObject([
      { name: "ridge.png", versions: [{ number: 1 }] },
    ]);

    const earlier = await runAs(SESSION, "ask", [
      "--issue",
      key,
      "--question",
      showing(1),
      "--options-json",
      options,
      "--image",
      ridge,
    ]);
    const earlierOutput = earlier.stdout + earlier.stderr;
    expect(earlier.code, earlierOutput).not.toBe(0);
    expect(earlierOutput).toMatch(/CAP_EXCEEDED.*32\d{3}/s);
    expect(await readArtifacts(key), earlierOutput).toEqual(artifactsBefore);
    expect(await listAsks(), earlierOutput).toEqual(asksBefore);

    const id = await ask(key, showing(2), "--options-json", options, "--image", ridge);
    await expectAsk(key, id, showing(2), [`dispatch://${key}/artifact/ridge-png`]);
    expect((await readArtifacts(key)).filter((row) => row.name.endsWith(".png"))).toMatchObject([
      { name: "ridge.png", versions: [{ number: 1 }, { number: 2 }] },
    ]);
  }, 10_000);

  test("an ask's picture gets the address Dispatch assigns when a retired document holds its slug", async () => {
    const { key } = await createIssue(
      PROJECT,
      "Picture a ridge whose slug a retired document holds"
    );
    await retireDocument(key);
    const ridge = await picture(key, "ridge.png");
    const listAsks = () =>
      asPerson<AskRead["ask"][]>("GET", `/api/v1/issues/${key}/asks?state=all`);
    const artifactsBefore = await readArtifacts(key);
    const asksBefore = await listAsks();

    const dry = await runAs(SESSION, "ask", [
      "--issue",
      key,
      "--question",
      QUESTION,
      "--image",
      ridge,
      "--dry-run",
    ]);
    expect(dry.code, dry.stdout + dry.stderr).toBe(0);
    expect(await readArtifacts(key)).toEqual(artifactsBefore);
    expect(await listAsks()).toEqual(asksBefore);

    const id = await ask(key, QUESTION, "--image", ridge);

    const address = `dispatch://${key}/artifact/ridge-png-2`;
    await expectAsk(key, id, `${QUESTION}\n\n![ridge.png](${address}@v1)`, [address]);
  }, 5_000);
});
