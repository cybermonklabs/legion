
for (const [account, other] of [["alice", "bob"], ["bob", "alice"]] as const) {
  test(`login recovery follows the first returning tab for ${account} ${other} ${account}`, async ({ playwright }) => {
    test.setTimeout(90_000);
    const { issue, path } = await issueFixture("Locate the owner's draft after restart");
    const ask = await createAsk(issue.key, { question: "Where did the answer draft go?" }, {
      actor: { kind: "session", id: "restart-witness" }, as: "agent", process: "a",
    });
    const conversationPath = `${origin}/issues/${issue.key}/conversation`;
    const name = `dispatch.draft:answer:${ask.id}`;
    const answerBox = (page: Page) => page.getByTestId("main-content")
      .getByTestId(`ask-${ask.id}`).locator("[data-ask-answer]");
    const stateOf = (page: Page) => page.evaluate((name) => {
      const owner = sessionStorage.getItem("dispatch.tab-owner");
      const textOf = (bytes: string | null) => bytes === null ? null : JSON.parse(bytes).text;
      const stored = Object.keys(localStorage).filter((key) => key.endsWith(`:${name}`));
      return {
        owner,
        session: textOf(sessionStorage.getItem(name)),
        copies: stored.map((key) => ({ key, text: textOf(localStorage.getItem(key)) })),
      };
    }, name);
    const profile = await mkdtemp(join(tmpdir(), "restart-login-tab-"));
    const launch = () => playwright.chromium.launchPersistentContext(profile, { serviceWorkers: "block" });
    let context: BrowserContext | undefined;
    try {
      context = await launch();
      await pin(context, "b");
      await signIn(context, account);
      const writer = await context.newPage();
      await expectServing(writer, await writer.goto(conversationPath), "b");
      await answerBox(writer).fill(answerDraft);
      await expect.poll(async () => (await stateOf(writer)).copies.map(({ text }) => text)).toEqual([answerDraft]);
      const writerState = await stateOf(writer);
      expect(writerState.owner).toEqual(expect.any(String));
      expect(writerState.session).toBe(answerDraft);
      await context.close();
      context = undefined;

      context = await launch();
      await pin(context, "a");
      await signIn(context, other);
      const otherPage = await context.newPage();
      await expectServing(otherPage, await otherPage.goto(conversationPath), "a");
      const auth = await context.request.get(`${origin}/auth/whoami`);
      expect(auth.status()).toBe(200);
      expect(await auth.json()).toMatchObject({ login: other });
      await expect(answerBox(otherPage)).toHaveValue("");
      expect(await stateOf(otherPage)).toMatchObject({ session: null, copies: writerState.copies });
      await context.close();
      context = undefined;

      context = await launch();
      await pin(context, "a");
      await signIn(context, account);
      const first = await context.newPage();
      await openDoc(first, path, "a");
      const second = await context.newPage();
      await expectServing(second, await second.goto(conversationPath), "a");
      await expect(answerBox(second)).toBeEditable();
      const firstBefore = await stateOf(first);
      const secondBefore = await stateOf(second);
      const secondValue = await answerBox(second).inputValue();
      await first.getByRole("tab", exact("Conversation")).click();
      await expect(first).toHaveURL(conversationPath);
      await expect(answerBox(first)).toBeEditable();
      const firstAfter = await stateOf(first);
      const firstValue = await answerBox(first).inputValue();
      report("login-draft-location", {
        account, other, writerState, firstBefore, secondBefore, secondValue, firstAfter, firstValue,
      });
      expect(firstBefore.owner).not.toBe(secondBefore.owner);
      expect(firstBefore.session, "the first returning tab took the answer draft").toBe(answerDraft);
      expect(secondBefore.session, "the new tab does not take work from an open owner").toBeNull();
      expect(secondValue).toBe("");
      await expect(answerBox(first)).toHaveValue(answerDraft);
    } finally {
      await context?.close();
    }
  });
}
