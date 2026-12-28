
import type { CommentAttempt } from "./restart-witness-proxy";

const witnessUrl = `${origin}/_restart-witness/comments`;
const witnessPath = (key: string) => `/api/v1/issues/${encodeURIComponent(key)}/comments`;

async function configureWitness(input: object) {
  const response = await fetch(witnessUrl, {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(input),
  });
  expect(response.status, "loopback fixture configured").toBe(204);
}

async function witnessed(): Promise<CommentAttempt[]> {
  const response = await fetch(witnessUrl);
  expect(response.status, "loopback fixture is observing the intended path").toBe(200);
  return response.json();
}

function transmitted({ method, path, key, body }: CommentAttempt) {
  return { method, path, key, body: JSON.parse(body) };
}

async function noReaderPosts(): Promise<void> {
  expect((await witnessed()).filter(({ upstream }) => upstream === "a"), "reader sends zero before Retry").toHaveLength(0);
}

for (const [engine, initial, control] of [
  ["chromium", "hold", true],
  ["chromium", "hold", false],
  ["firefox", "hold", false],
  ["webkit", "hold", false],
  ["chromium", "commit", false],
] as const) {
  test(`proxy witness ${engine} ${initial} ${control ? "planted request" : "explicit Retry"}`, async ({ playwright }) => {
    test.setTimeout(120_000);
    const { issue, id, path } = await issueFixture("Independent proxy-observed restart");
    await configureWitness({ path: witnessPath(issue.key), b: initial });
    const profile = await mkdtemp(join(tmpdir(), "restart-proxy-witness-"));
    const launch = () => playwright[engine].launchPersistentContext(profile, { serviceWorkers: "block" });
    let active: BrowserContext | undefined;
    try {
      active = await launch();
      await pin(active, "b");
      await signIn(active, "alice");
      const writer = active.pages()[0] ?? await active.newPage();
      await openDoc(writer, path, "b");
      await pressComment(writer, unsent);
      await expect.poll(async () => (await witnessed()).map(({ upstream, status }) => ({ upstream, status })))
        .toEqual([{ upstream: "b", status: initial === "commit" ? 201 : null }]);
      const first = (await witnessed())[0]!;
      expect(first).toMatchObject({ method: "POST", path: witnessPath(issue.key), key: expect.any(String) });
      expect(first.key).not.toBe("");
      expect(JSON.parse(first.body)).toMatchObject({ body: unsent, anchor: { artifact: id, mark_id: expect.any(String) } });
      await expect.poll(async () => Object.values((await workBytes(writer, first.key!, unsent)).restart).length).toBeGreaterThan(0);
      const before = await listComments(issue.key, id, { process: "a" });
      expect(before.map(({ body }) => body)).toEqual(initial === "commit" ? [unsent] : []);
      console.log("witness-writer-close-start", JSON.stringify({ engine, initial, at: Date.now() }));
      await active.close();
      active = undefined;
      console.log("witness-writer-close-end", JSON.stringify({ engine, initial, at: Date.now() }));

      active = await launch();
      await pin(active, "a");
      await signIn(active, "alice");
      const reader = active.pages()[0] ?? await active.newPage();
      await openDoc(reader, path, "a");
      const retry = pendingWrites(reader).getByRole("button", exact("Retry"));
      await expect(retry).toBeVisible({ timeout: 1500 });
      await expect(pendingWrites(reader).getByRole("button", exact("Discard"))).toBeVisible();
      expect((await witnessed()).filter(({ upstream }) => upstream === "b")).toHaveLength(1);
      expect(await listComments(issue.key, id, { process: "a" })).toEqual(before);
      if (control) {
        await reader.evaluate(({ path, key, body }) => {
          void fetch(path, { method: "POST", body, headers: { "Idempotency-Key": key!, "Content-Type": "application/json" } });
        }, first);
        await expect.poll(async () => (await witnessed()).filter(({ upstream }) => upstream === "a").length).toBe(1);
        await expect(noReaderPosts()).rejects.toThrow("reader sends zero before Retry");
        expect(await listComments(issue.key, id, { process: "a" })).toEqual([]);
        console.log("witness-control-caught-reader-send");
        return;
      }
      await noReaderPosts();
      await configureWitness({ a: "forward" });
      await retry.click();
      try {
        await expect.poll(async () => (await witnessed()).map(({ upstream, status }) => [upstream, status]))
          .toEqual([["b", initial === "commit" ? 201 : null], ["a", 201]]);
      } catch (error) {
        const pending = await witnessed();
        const stored = await listComments(issue.key, id, { process: "a" });
        const asReader = await active.request.get(`${origin}${witnessPath(issue.key)}`, { params: { artifact: id } });
        report("failed-same-key-retry", { engine, initial, pending, stored, readStatus: asReader.status(), readerBody: await asReader.text() });
        throw error;
      }
      const replay = (await witnessed())[1]!;
      expect(transmitted(replay)).toEqual(transmitted(first));
      expect(replay.body).toBe(first.body);
      await expect(retry).toHaveCount(0);
      await expect.poll(() => workBytes(reader, first.key!, unsent)).toEqual({ session: {}, restart: {} });
      const after = await listComments(issue.key, id, { process: "a" });
      expect(after.map(({ anchor, body }) => ({ body, quote: anchor?.quote }))).toEqual([{ body: unsent, quote }]);
      if (initial === "commit") expect(after[0]?.id).toBe(before[0]?.id);
      await active.close();
      active = undefined;
      const attempts = await witnessed();
      expect(attempts).toHaveLength(2);
      report("independent-proxy-retry", { engine, initial, attempts, stored: after.map(({ id, anchor, body }) => ({ id, anchor, body })) });
    } finally {
      await active?.close();
      await configureWitness({ finish: true });
    }
  });
}

test("proxy witness WebKit observes writer teardown after the original browser abort", async ({ playwright }) => {
  const { issue, id, path } = await issueFixture("Independent WebKit abort diagnosis");
  await configureWitness({ path: witnessPath(issue.key) });
  const profile = await mkdtemp(join(tmpdir(), "webkit-abort-proxy-"));
  const launch = () => playwright.webkit.launchPersistentContext(profile, { serviceWorkers: "block" });
  const writer = await launch();
  let reader: BrowserContext | undefined;
  const intercepted = await watchComments(writer);
  try {
    await pin(writer, "b");
    await signIn(writer, "alice");
    const owner = await writer.newPage();
    await openDoc(owner, path, "b");
    await pressComment(owner, unsent);
    await expect.poll(() => intercepted.attempts.length).toBe(1);
    const first = intercepted.attempts[0]!;
    const aborted = owner.waitForEvent("requestfailed", isComment);
    intercepted.discardHeld();
    await aborted;
    expect(await witnessed()).toEqual([]);
    expect(await listComments(issue.key, id, { process: "a" })).toEqual([]);
    console.log("witness-after-abort-close-start", JSON.stringify({ at: Date.now(), key: first.key, path: first.path }));
    await writer.close();
    console.log("witness-after-abort-close-end", JSON.stringify({ at: Date.now() }));
    reader = await launch();
    await pin(reader, "a");
    await signIn(reader, "alice");
    const recovered = await reader.newPage();
    await openDoc(recovered, path, "a");
    await expect(pendingWrites(recovered).getByRole("button", exact("Retry"))).toBeVisible();
    const attempts = await witnessed();
    report("independent-webkit-abort", { first, attempts });
    expect(await listComments(issue.key, id, { process: "a" })).toEqual([]);
    await noReaderPosts();
    expect(attempts.filter(({ upstream }) => upstream === "b"), "writer sent a comment after Playwright reported abort").toEqual([]);
  } finally {
    await reader?.close();
    await writer.close();
    intercepted.discardHeld();
    await configureWitness({ finish: true });
  }
});

for (const [account, other] of [["alice", "bob"], ["bob", "alice"]] as const) {
  test(`proxy witness restart login order ${account} ${other} ${account}`, async ({ playwright }) => {
    test.setTimeout(90_000);
    const { issue, id, path } = await issueFixture("Recovery shared browser isolation");
    const ask = await createAsk(issue.key, { question: "Private answer draft?" }, {
      actor: { kind: "session", id: "restart-witness" }, as: "agent", process: "a",
    });
    await configureWitness({ path: witnessPath(issue.key) });
    const profile = await mkdtemp(join(tmpdir(), "restart-account-witness-"));
    let original: CommentAttempt | undefined;
    try {
      for (const [phase, login, build] of [["create", account, "b"], ["other", other, "a"], ["return", account, "a"]] as const) {
        const context = await playwright.chromium.launchPersistentContext(profile, { serviceWorkers: "block" });
        try {
          await pin(context, build);
          await signIn(context, login);
          const doc = context.pages()[0] ?? await context.newPage();
          await openDoc(doc, path, build);
          if (phase === "create") {
            await pressComment(doc, unsent);
            await expect.poll(async () => (await witnessed()).length).toBe(1);
            original = (await witnessed())[0]!;
            expect(original.key).toEqual(expect.any(String));
          } else {
            const retry = pendingWrites(doc).getByRole("button", exact("Retry"));
            if (phase === "other") await expect(retry).toHaveCount(0);
            else await expect(retry).toBeVisible({ timeout: 1500 });
            expect(original).toBeDefined();
            expect(Object.keys((await workBytes(doc, original!.key!, unsent)).restart).length).toBeGreaterThan(0);
          }
          const conversation = await context.newPage();
          await expectServing(conversation, await conversation.goto(`${origin}/issues/${issue.key}/conversation`), build);
          const box = conversation.getByTestId("main-content").getByTestId(`ask-${ask.id}`).locator("[data-ask-answer]");
          await expect(box).toBeEditable();
          if (phase === "create") {
            await box.fill(answerDraft);
            await expect.poll(async () => Object.values((await workBytes(conversation, ask.id, answerDraft)).restart).length).toBeGreaterThan(0);
          } else {
            await expect(box).toHaveValue(phase === "other" ? "" : answerDraft);
          }
          await expectNoComments(doc, issue.key, id);
          await noReaderPosts();
        } finally { await context.close(); }
      }
      expect(await witnessed()).toHaveLength(1);
      report("independent-restart-login", { account, other, writerPosts: 1, automaticPosts: 0 });
    } finally { await configureWitness({ finish: true }); }
  });
}
