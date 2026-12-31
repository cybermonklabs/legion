
def reader_four(tree, D8):
    """The points of the reader of the failing steps and of the unsubscribe rows of Oh My Pi."""
    p=LB+"host-records-claude-early-end.ts"
    x=tree[p]
    a=x.index("async function stepsFail("); b=x.index("/** A step hook of another plugin throws.")
    s=x[a:b]
    s=one(s,"""    await orRefuse("No turn ended before its request", async () => (await failures()).length > 0);
""","""    if (!(await soon(async () => (await failures()).length > 0, 60_000))) {
      if (isRead()) throw new Refusal("The turn did not compact before its request");
      assert.fail(`The message of ${from} started no turn`);
    }
""")
    s=one(s,"""    const cameByItself = await soon(isRead, COMES_BY_ITSELF_MS);
    if (!cameByItself) await typedOn(scenarios, host, "a-summary-works-again", words);
""","""    const worksAgainAt = Date.now();
    const cameByItself = await soon(isRead, when === "once" ? COMES_AGAIN_MS : COMES_BY_ITSELF_MS);
    const typed = cameByItself
      ? undefined
      : await typedOn(scenarios, host, "a-summary-works-again", words);
""")
    s=one(s,"""    const allFailed = (await failures()).length;
""","""    const allFailed = (await failures()).length;
    const readAt: number | undefined = later().find((each) => reads(each, words))?.at;
    const firstDone = doneAt(scenarios, host, words);
""")
    s=one(s,"""      compactions: later().filter(isCompaction).length,
""","""      compactions: later().filter(isCompaction).length,
      readMs: readAt === undefined ? null : readAt - worksAgainAt,
      doneAfterReadMs:
        readAt === undefined || firstDone === undefined ? null : firstDone - readAt,
      typed: typed ?? null,
""")
    i=s.index("    if (wentOn)\n"); j=s.index("    if (when === \"once\" && allFailed > 1)")
    went=s[i:j]
    s=s[:i]+s[j:]
    k=s.index("    assert(\n      when !== \"once\" || cameByItself,")
    s=s[:k]+went+"""    if (typed?.didThePromptCarryIt)
      throw new Refusal(`The next prompt held the message's words: ${JSON.stringify(seen)}`);
"""+s[k:]
    s=one(s,"""    assert(
      seen.mostInOneRequest <= 1,""","""    assert(
      firstDone! >= readAt! - SAME_MOMENT_MS,
      `The message counted before a request carried it: ${JSON.stringify(seen)}`
    );
    assert(
      seen.mostInOneRequest <= 1,""")
    a2=s.index("    if (when === \"once\" && allFailed > 1)"); b2=s.index("    assert(\n      failed.length <= MOST_FAILED_TURNS")
    once=s[a2:b2]; s=s[:a2]+s[b2:]
    s=s.replace("    if (wentOn)\n", once+"    if (wentOn)\n",1)
    x=x[:a]+s+x[b:]
    tree[p]=x
    q=LB+"host-records-pi-unsubscribe.ts"
    t=tree[q]
    t=one(t,"""  if ((await confirmedAfterMs(follower, ended)) === null)
    throw new Refusal("Dispatch was never told that the follow ended");
""","""  assert(
    (await confirmedAfterMs(follower, ended)) !== null,
    "Dispatch was never told that the follow ended"
  );
""")
    t=one(t,"""  const follower = { relay, session: host.id };
""","""  const follower = { relay, session: host.id };
  if ((await listed(follower, ended)) === undefined)
    throw new Refusal("The issue's page does not show the session before the request");
""")
    t=one(t,"""  if (formsOf(ended).some((topic) => follows.includes(topic)))
    throw new Refusal(`The running session still follows the issue: ${follows.join(" ")}`);
  return { ended, kept };
""","""  assert(
    !formsOf(ended).some((topic) => follows.includes(topic)),
    `The running session still follows the issue: ${follows.join(" ")}`
  );
  await idle(host);
  await Bun.sleep(QUIET_MS);
  return { ended, kept };
""")
    t=one(t,"""async function comment(scenarios""","""const idle = (host: PiHost): Promise<true> =>
  until("Oh My Pi to be idle", async () => {
    const { streaming, settled, queued } = await host.state();
    return streaming === false && settled === true && queued === 0 ? true : undefined;
  }, 120_000);

async function comment(scenarios""")
    t=one(t,"""  { ended, kept }: Issues,
  when: string
): Promise<void> {
""","""  { ended, kept }: Issues,
  when: string,
  isOnlyRecorded = false
): Promise<void> {
""")
    t=one(t,"""  await host.capture(when.replaceAll(" ", "-"));
""","""  await host.capture(when.replaceAll(" ", "-"));
  if (isOnlyRecorded) return;
""")
    t=one(t,"""    throw new Refusal("Oh My Pi did not go back to the first session");
  await stillEnded(scenarios, host, host.id, issues, "after the return");
""","""    throw new Refusal("Oh My Pi did not go back to the first session");
  await until("the first session after the return", async () =>
    (await host.state()).session === host.id ? true : undefined
  );
  await stillEnded(scenarios, host, host.id, issues, "after the return");
  await idle(host);
  await host.kill();
  const launch = host.launch.bind(host);
  host.launch = (resume, plugin) => ({ ...launch(resume, plugin), session: fork });
  try {
    await host.start(true, undefined, false);
  } finally {
    host.launch = launch;
  }
  if ((await host.state()).session !== fork) throw new Refusal("Oh My Pi did not open the fork");
  await stillEnded(scenarios, host, fork, issues, "in the fork after a restart");
""")
    t=one(t,"""  await stillEnded(scenarios, host, host.id, issues, "with the older plugin");
""","""  await stillEnded(scenarios, host, host.id, issues, "with the older plugin", true);
  await idle(host);
""")
    tree[q]=t
