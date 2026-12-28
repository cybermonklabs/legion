
for (const engine of ["chromium", "firefox", "webkit"] as const) {
  test(`recovery witness ${engine} keeps a draft on restart and never restores a cleared draft`, async ({ playwright }) => {
    const { issue } = await issueFixture("An answer kept on restart");
    const ask = await createAsk(issue.key, {question: "Answer after a restart?"}, {
      actor: {kind: "session", id: "e2e-answer-owner"}, as:"agent", process:"a",
    });
    const profile = await mkdtemp(join(tmpdir(), "answer-restored-"));
    for (const phase of ["write", "read", "after-clear"] as const) {
      const context = await playwright[engine].launchPersistentContext(profile, { serviceWorkers: "block" });
      try {
        const build = phase === "write" ? "b" : "a";
        await pin(context, build);
        await signIn(context, "alice");
        const page = await context.newPage();
        await expectServing(page, await page.goto(`${origin}/issues/${issue.key}/conversation?phase=${phase}`), build);
        const box = page.getByTestId("main-content").getByTestId(`ask-${ask.id}`).locator("[data-ask-answer]");
        await expect(box).toBeEditable();
        if (phase === "write") {
          await box.fill(answerDraft);
          await expect.poll(async () => Object.keys((await workBytes(page, ask.id, answerDraft)).restart).length).toBeGreaterThan(0);
        } else if (phase === "read") {
          await expect(box).toHaveValue(answerDraft);
          await box.fill("");
          await expect.poll(() => workBytes(page, ask.id, answerDraft)).toEqual({ session: {}, restart: {} });
        } else {
          await expect(box).toHaveValue("");
          expect(await workBytes(page, ask.id, answerDraft)).toEqual({ session: {}, restart: {} });
        }
      } finally { await context.close(); }
    }
  });

  test(`recovery witness ${engine} sends nothing on restart and retries the original comment once`, async ({ playwright }) => {
    const { issue, id, path } = await issueFixture("A kept anchored request");
    const profile = await mkdtemp(join(tmpdir(), "request-restored-"));
    let originalRequest: Attempt | undefined;
    for (const build of ["b", "a"] as const) {
      const context = await playwright[engine].launchPersistentContext(profile, { serviceWorkers: "block" });
      const posts = await watchComments(context);
      try {
        await pin(context, build);
        await signIn(context, "alice");
        const page = await context.newPage();
        await openDoc(page, path, build);
        if (build === "b") {
          await pressComment(page, unsent);
          await expect.poll(() => posts.attempts.length).toBe(1);
          originalRequest = posts.attempts[0];
          if (!originalRequest) throw new Error("Missing original browser request");
          await expect.poll(async () => Object.keys((await workBytes(page, originalRequest!.key, unsent)).restart).length).toBeGreaterThan(0);
          const aborted = page.waitForEvent("requestfailed", isComment);
          posts.discardHeld();
          await aborted;
          expect(await listComments(issue.key, id, {process:"a"})).toEqual([]);
        } else {
          if (!originalRequest) throw new Error("Missing original browser request");
          const retry = pendingWrites(page).getByRole("button", exact("Retry"));
          await expect(retry).toBeVisible();
          await expect(pendingWrites(page).getByRole("button", exact("Discard"))).toBeVisible();
          expect(posts.attempts).toEqual([]);
          expect(await listComments(issue.key, id, {process:"a"})).toEqual([]);
          await retry.click();
          await expect.poll(() => posts.attempts.length).toBe(1);
          expect(posts.attempts[0]).toEqual({...originalRequest,tab:posts.tab(page)});
          posts.release(posts.attempts[0]!);
          await expect.poll(async () => (await listComments(issue.key, id, { process:"a" })).map(({anchor,body}) => ({body,quote:anchor?.quote}))).toEqual([{body:unsent,quote}]);
          await expect.poll(() => workBytes(page, originalRequest!.key, unsent)).toEqual({session:{},restart:{}});
          expect(posts.attempts).toHaveLength(1);
        }
      } finally { await context.close(); posts.discardHeld(); }
    }
  });

  test(`recovery witness ${engine} warns before losing an unpersisted request`, async ({ playwright }) => {
    const {path} = await issueFixture("A refused restart copy");
    const profile = await mkdtemp(join(tmpdir(), "request-refused-"));
    const context = await playwright[engine].launchPersistentContext(profile, {serviceWorkers:"block"});
    const posts = await watchComments(context);
    try {
      await pin(context,"a");
      await signIn(context,"alice");
      const page = await context.newPage();
      await page.addInitScript(() => {
        const put = Storage.prototype.setItem;
        Storage.prototype.setItem = function(key,value) {
          if (this === localStorage && key.startsWith("dispatch.restart:")) throw new DOMException("No space","QuotaExceededError");
          return put.call(this,key,value);
        };
      });
      await openDoc(page,path,"a");
      await pressComment(page,unsent);
      await expect.poll(() => posts.attempts.length).toBe(1);
      await expect(pendingWrites(page).getByRole("alert")).toContainText("will not survive a browser restart");
      const dialog = page.waitForEvent("dialog");
      await page.close({runBeforeUnload:true});
      expect((await dialog).type()).toBe("beforeunload");
    } finally { await context.close(); posts.discardHeld(); }
  });
}

test("recovery witness two readers race for a closed owner's comment", async ({ browser }) => {
  const { issue,id,path } = await issueFixture("Two readers, one original key");
  const context = await browser.newContext({serviceWorkers:"block"});
  const posts = await watchComments(context);
  try {
    await pin(context,"b");
    await signIn(context,"alice");
    const owner = await context.newPage();
    await openDoc(owner,path,"b");
    await pressComment(owner,unsent);
    await expect.poll(() => posts.attempts.length).toBe(1);
    const first = posts.attempts[0]!;
    await pin(context,"a");
    const others = [await context.newPage(),await context.newPage()];
    for (const page of others) {
      await openDoc(page,path,"a");
      await expect(pendingWrites(page)).toContainText(/another tab/i);
      await expect(pendingWrites(page).getByRole("button",exact("Retry"))).toHaveCount(0);
    }
    await owner.close();
    posts.discardHeld();
    const buttons = others.map(page => pendingWrites(page).getByRole("button",exact("Retry")));
    for (const button of buttons) await expect(button).toBeVisible();
    expect(posts.attempts).toHaveLength(1);
    await Promise.all(buttons.map(button => button.evaluate(node => (node as HTMLButtonElement).click())));
    await expect.poll(() => posts.attempts.length).toBe(2);
    const sent = posts.attempts[1]!;
    expect(sent).toEqual({...first,tab:sent.tab});
    expect(sent.tab).not.toBe(first.tab);
    posts.release(sent);
    await expect.poll(async () => (await listComments(issue.key,id,{process:"a"})).map(r => r.body)).toEqual([unsent]);
    for (const page of others) await expect.poll(() => workBytes(page,first.key,unsent)).toEqual({session:{},restart:{}});
    expect(posts.attempts).toHaveLength(2);
  } finally { await context.close(); posts.discardHeld(); }
});
