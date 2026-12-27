/** @stack real opens the spec's live editor and its margin thread */
import {
  baseUrl,
  createAsk,
  createComment,
  createIssue,
  createMessage,
  createProject,
  getAsk,
} from "./api";
import { openSpec } from "./editor";
import { seedFakeGithub } from "./fake-github-helpers";
import {
  ANCHOR,
  conversationTurn,
  expandedComment,
  expectIssueReference,
  openMarginThread,
  PERSON_LOGIN,
  PERSON_REFERENCE,
  questionBlock,
  questionText,
  RENDERED_BODY,
  type ReferenceWorld,
  referenceAgent,
  seedReferenceWorld,
} from "./reference-surfaces";
import {
  assertSelectedQuestionLinks,
  dropSelectedQuestionTextControl,
  expectSelectedQuestionSurfaceFault,
  expectSelectedQuestionSurfaceText,
  expectSelectedQuestionText,
  hasActiveDecodeControls,
  hideSelectedQuestionReferenceControl,
  installSelectedQuestionFault,
  installSelectedQuestionSurfaceFault,
  MISSING_QUESTION_DOCUMENT,
  markSelectedQuestionResponses,
  releaseAfter,
  releaseAll,
  SELECTED_QUESTION_FORMS,
  seedSelectedQuestionLinks,
  seedSelectedQuestionSurface,
  selectedQuestionBodies,
  selectedQuestionErrorAlertShown,
  selectedQuestionResponseWindow,
  selectedQuestionSurfaceBody,
  selectedQuestionSurfaceFaultProblems,
  selectedQuestionSurfacePath,
  selectedQuestionSurfaceTextCheck,
  selectedQuestionTextCheck,
  selectQuestionDocument,
  setSelectedQuestionSurfaceMissing,
  setSelectedQuestionSurfaceReserved,
  watchSelectedQuestionLinks,
  watchSelectedQuestionSurface,
} from "./selected-question-links";
import { setSelectedQuestionReserved } from "./selected-question-reservation";
import { navigateInApp } from "./sends";
import { settledState } from "./settled";
import { readAnswered } from "./single-reads";
import { expect, type Locator, type Page, test } from "./test";
import { expectNothingLater, watchLoad } from "./traffic";
import { asUser } from "./users";

test.setTimeout(180_000);

interface Form {
  readonly name: string;
  reference(world: ReferenceWorld): string;
  title(world: ReferenceWorld): string;
  href(world: ReferenceWorld): string;
  readonly missing?: string;
}

const missingIssue = `${baseUrl}/issues/CORE-999999`;

const FORMS: readonly Form[] = [
  {
    href: (world) => `/issues/${world.target.key}`,
    name: "a dispatch:// address",
    reference: (world) => world.targets.Issue.address,
    title: (world) => world.target.title,
  },
  {
    href: (world) => `/issues/${world.target.key}`,
    name: "a dashboard address",
    reference: (world) => `${baseUrl}/issues/${world.target.key}`,
    title: (world) => world.target.title,
  },
  {
    href: (world) => `/issues/${world.target.key}`,
    name: "a bare issue key",
    reference: (world) => world.target.key,
    title: (world) => world.target.title,
  },
  {
    href: (world) => `/issues/${world.host.key}/asks/${world.questions.q2?.id}`,
    name: "a #id",
    reference: () => "#q2",
    title: () => questionText("q2", "spec"),
  },
  {
    href: (world) => `/issues/${world.host.key}/comments/${world.items.comment.id}`,
    name: "a dispatch:// address whose id is written short",
    reference: (world) =>
      `dispatch://${world.host.key}/comment/${world.items.comment.id.slice(0, 8)}`,
    title: () => "The rollout waits on the cache.",
  },
  {
    href: () => "/issues/CORE-999999",
    missing: "/api/v1/issues/CORE-999999/summary",
    name: "a dashboard address whose issue is missing",
    reference: () => missingIssue,
    title: () => missingIssue,
  },
];

interface Card {
  readonly title: string;
  readonly href: string;
}

async function expectCards(reply: Locator, cards: readonly Card[]): Promise<void> {
  const links = reply.getByRole("region", { name: "References" }).getByRole("link");
  await expect(links).toHaveCount(cards.length);
  for (const [index, { href, title }] of cards.entries()) {
    await expect(links.nth(index)).toHaveAttribute("href", href);
    await expect(links.nth(index).locator("span").first()).toHaveText(title);
  }
}

interface Replies {
  readonly root: string;
  readonly ask: string;
  readonly comments: readonly string[];
  readonly messages: readonly string[];
  readonly count: number;
}

async function seedReplies(world: ReferenceWorld, bodies: readonly string[]): Promise<Replies> {
  const root = await createComment(
    world.host.key,
    { anchor: { artifact: "spec", quote: ANCHOR }, body: "Where does this land?" },
    referenceAgent
  );
  expect(root.anchor?.quote).toBe(ANCHOR);
  for (const body of bodies) {
    await createComment(world.host.key, { body, reply_to: root.id }, referenceAgent);
  }
  const ask = await createAsk(
    world.host.key,
    { options: [{ label: "Now" }, { label: "Later" }], question: "When should it roll out?" },
    referenceAgent
  );
  for (const body of bodies) {
    await createComment(world.host.key, { ask_id: ask.id, body }, referenceAgent);
  }
  expect(((await getAsk(ask.id)).replies ?? []).map((reply) => reply.body)).toEqual([...bodies]);
  const comments: string[] = [];
  for (const body of bodies) {
    comments.push((await createComment(world.host.key, { body }, referenceAgent)).id);
  }
  const messages: string[] = [];
  for (const body of bodies) {
    messages.push((await createMessage(world.host.key, { body }, referenceAgent)).id);
  }
  return { ask: ask.id, comments, count: bodies.length, messages, root: root.id };
}

async function readReplies(
  page: Page,
  project: string,
  world: ReferenceWorld,
  replies: Replies,
  check: (drawn: readonly Locator[]) => Promise<void>,
  settled: () => Promise<unknown> = async () => {}
): Promise<void> {
  let answered = settled();
  await openSpec(page, world.host.key, ANCHOR);
  const thread = (await openMarginThread(page, project, replies.root)).locator("li[data-reply]");
  await expect(thread).toHaveCount(replies.count);
  await answered;
  await check(Array.from({ length: replies.count }, (_, index) => thread.nth(index)));

  answered = settled();
  await page.goto("/");
  const inbox = page.getByTestId(`ask-${replies.ask}`).getByTestId(`thread-${replies.ask}`);
  const inboxReplies = inbox.locator("li");
  const fold = inbox.getByRole("button", { name: /^Show \d+ earlier repl/u });
  const shown = await settledState("the Inbox's ask thread", [
    ["folded", fold],
    ["whole", inboxReplies.nth(replies.count - 1)],
  ]);
  if (shown === "folded") {
    await fold.click();
  }
  await expect(inboxReplies).toHaveCount(replies.count);
  await answered;
  await check(Array.from({ length: replies.count }, (_, index) => inboxReplies.nth(index)));

  answered = settled();
  await page.goto(`/issues/${world.host.key}/conversation`);
  await answered;
  const comments: Locator[] = [];
  for (const id of replies.comments) {
    comments.push(await expandedComment(page, id));
  }
  await check(comments);
  await check(replies.messages.map((id) => conversationTurn(page, "message", id)));
}

for (const form of FORMS) {
  // SLOW(>=2s): seeds the shared world, writes two replies to each of four surfaces and reads
  test(`a reply that is only ${form.name} shows its card in the margin, the Inbox thread, a Conversation comment and a Conversation message; one with text beside it shows none`, async ({
    browser,
  }, testInfo) => {
    const world = await seedReferenceWorld();
    const reference = form.reference(world);
    const card = { href: form.href(world), title: form.title(world) };
    const replies = await seedReplies(world, [
      reference,
      `Beside the reference: ${reference} today.`,
    ]);

    const context = await asUser(browser, "alice");
    await releaseAfter(
      async () => {
        const page = await context.newPage();
        const { missing } = form;
        await readReplies(
          page,
          testInfo.project.name,
          world,
          replies,
          async ([only, beside]) => {
            if (only === undefined || beside === undefined) {
              throw new Error("two replies");
            }
            await expectCards(only, [card]);
            await expect(beside).toContainText("Beside the reference");
            await expect(beside.getByRole("region", { name: "References" })).toHaveCount(0);
          },
          missing === undefined
            ? undefined
            : () => readAnswered(page, (read) => read.pathname === missing, 404)
        );
      },
      async () => {
        await context.close();
      }
    );
  });
}

// SLOW(>=2s): two readers cross readable, missing, denied and restored selections and two real-response fault legs.
test("a reply that is only a #id keeps its selected nonprimary destination, or its complete unlinked text when that selection is missing, and links there again when restored", async ({
  browser,
}, testInfo) => {
  const world = await seedReferenceWorld();
  const fixture = await seedSelectedQuestionLinks(world);
  const target = { id: fixture.document, issue: fixture.issue, kind: "artifact" as const };
  let reserved = false;
  await releaseAfter(
    async () => {
      for (const selection of [
        { document: fixture.document, name: "readable nonprimary document", reserved: false },
        { document: MISSING_QUESTION_DOCUMENT, name: "missing selected document", reserved: false },
        { document: fixture.document, name: "denied selected document", reserved: true },
        { document: fixture.document, name: "restored original selection", reserved: false },
      ]) {
        if (reserved) {
          await setSelectedQuestionReserved(target, false);
          reserved = false;
        }
        await selectQuestionDocument(fixture, selection.document);
        if (selection.reserved) {
          await setSelectedQuestionReserved(target, true);
          reserved = true;
        }
        for (const login of ["alice", "bob"]) {
          await test.step(`${login}: ${selection.name}`, async () => {
            const context = await asUser(browser, login);
            await releaseAfter(
              async () => {
                const page = await context.newPage();
                const traffic = await watchLoad(page);
                const responses = watchSelectedQuestionLinks(page, fixture);
                const linked =
                  selection.document !== MISSING_QUESTION_DOCUMENT &&
                  (!selection.reserved || login === "alice");
                await releaseAfter(
                  async () => {
                    await page.goto(`/issues/${fixture.issue}/conversation`);
                    const bodies = await selectedQuestionBodies(page, fixture);
                    await expectNothingLater(page, traffic, () =>
                      expectSelectedQuestionText(bodies, fixture, linked)
                    );
                    await responses.assert(linked ? fixture.document : null);
                    if (!linked) {
                      const body = bodies[0]?.body;
                      if (body === undefined) throw new Error("the exception has no text node");
                      await dropSelectedQuestionTextControl(
                        body,
                        selectedQuestionTextCheck(bodies, fixture, false)
                      );
                      await hideSelectedQuestionReferenceControl(
                        body,
                        selectedQuestionTextCheck(bodies, fixture, false)
                      );
                    }
                  },
                  () =>
                    releaseAll([
                      () =>
                        testInfo.attach(`selected-question-links-${login}-${selection.name}`, {
                          body: JSON.stringify(
                            { fixture, observations: responses.evidence(), selection },
                            null,
                            2
                          ),
                          contentType: "application/json",
                        }),
                      async () => {
                        responses.stop();
                      },
                      () => responses.assert(linked ? fixture.document : null),
                    ])
                );
              },
              async () => {
                await context.close();
              }
            );
          });
        }
      }
      await selectQuestionDocument(fixture, MISSING_QUESTION_DOCUMENT);
      for (const login of ["alice", "bob"]) {
        for (const leg of [
          { fault: "malformed", silence: false },
          { fault: "transport", silence: false },
          { fault: "malformed", silence: true },
        ] as const) {
          await test.step(`${login}: ${leg.fault}${leg.silence ? " decode-silencing control" : ""}`, async () => {
            const context = await asUser(browser, login);
            await releaseAfter(
              async () => {
                const page = await context.newPage();
                const traffic = await watchLoad(page);
                const responses = watchSelectedQuestionLinks(page, fixture);
                let fault: Awaited<ReturnType<typeof installSelectedQuestionFault>> | undefined;
                const errorAlert = page
                  .getByRole("alert")
                  .filter({ hasText: "Could not load the comments." });
                await releaseAfter(
                  async () => {
                    fault = await installSelectedQuestionFault(
                      page,
                      fixture,
                      leg.fault,
                      leg.silence
                    );
                    await page.goto(`/issues/${fixture.issue}/conversation`);
                    if (leg.silence) {
                      const bodies = await selectedQuestionBodies(page, fixture);
                      await expectNothingLater(page, traffic, () =>
                        expectSelectedQuestionText(bodies, fixture, false)
                      );
                      const obs = await fault.decodeObservation();
                      expect(
                        obs?.registered.length,
                        "this fault installation registered its own decode control"
                      ).toBeGreaterThan(0);
                      expect(
                        obs?.used,
                        "this fault installation's exact decode control ran"
                      ).toEqual(obs?.registered);
                      expect(
                        await selectedQuestionErrorAlertShown(page, "comments"),
                        "silently decoding malformed data as named none fails the settled existing-error predicate"
                      ).toBe(false);
                    } else {
                      await expectNothingLater(page, traffic, () =>
                        expect(errorAlert).toBeVisible()
                      );
                      await expect(
                        page.locator(`li[data-issue-comment-result="${fixture.replies[0]?.id}"]`)
                      ).toHaveCount(0);
                    }
                    expect(
                      fault.captured.length,
                      "the page met a fault derived from its actual source answer"
                    ).toBeGreaterThan(0);
                    await expect(
                      responses.assert(null),
                      "neither decode nor transport failure is intentional none"
                    ).rejects.toThrow(
                      leg.fault === "transport" ? "transport failure" : "decode failure"
                    );
                    console.info(
                      `selected-question control reply-${login}-${leg.fault}-${leg.silence ? "silent-decode" : "error-distinct"}: rejected ${leg.fault === "transport" ? "transport failure" : "decode failure"} as intentional none`
                    );
                  },
                  () =>
                    releaseAll([
                      () =>
                        testInfo.attach(`selected-question-${login}-${leg.fault}-${leg.silence}`, {
                          body: JSON.stringify(
                            {
                              capturedActualInputs: fault?.captured,
                              fixture,
                              observations: responses.evidence(),
                              syntheticFaultOnly: true,
                            },
                            null,
                            2
                          ),
                          contentType: "application/json",
                        }),
                      async () => {
                        responses.stop();
                      },
                      async () => {
                        await fault?.stop();
                      },
                      async () => {
                        await expect(responses.assert(null)).rejects.toThrow(
                          leg.fault === "transport" ? "transport failure" : "decode failure"
                        );
                      },
                    ])
                );
                expect(
                  await hasActiveDecodeControls(page),
                  "stopping the fault clears all active decode fallbacks and used flags"
                ).toBe(false);
                console.info(
                  `selected-question control reply-${login}-${leg.fault}-${leg.silence ? "silent-decode" : "error-distinct"}: fault released; no decode state`
                );
              },
              async () => {
                await context.close();
              }
            );
          });
        }
      }
      await test.step("two sequential different fixtures in the same browser document keep decode controls isolated", async () => {
        const secondHost = await createIssue(
          { project: "CORE", spec: questionBlock("q2", "spec"), title: "Second selected replies" },
          { login: "alice" }
        );
        const secondFixture = await seedSelectedQuestionLinks({ ...world, host: secondHost });
        const context = await asUser(browser, "bob");
        await releaseAfter(
          async () => {
            await selectQuestionDocument(secondFixture, MISSING_QUESTION_DOCUMENT);
            const page = await context.newPage();
            const traffic = await watchLoad(page);
            const firstResponses = watchSelectedQuestionLinks(page, fixture);
            let firstFault: Awaited<ReturnType<typeof installSelectedQuestionFault>> | undefined;
            await releaseAfter(
              async () => {
                await releaseAfter(
                  async () => {
                    firstFault = await installSelectedQuestionFault(
                      page,
                      fixture,
                      "malformed",
                      true
                    );
                    await page.goto(`/issues/${fixture.issue}/conversation`);
                    const firstBodies = await selectedQuestionBodies(page, fixture);
                    await expectNothingLater(page, traffic, () =>
                      expectSelectedQuestionText(firstBodies, fixture, false)
                    );
                    const firstObs = await firstFault.decodeObservation();
                    expect(
                      firstObs?.registered.length,
                      "the first fixture registered its own decode token"
                    ).toBeGreaterThan(0);
                    expect(
                      firstObs?.used,
                      "the first fixture consumed its own decode token"
                    ).toEqual(firstObs?.registered);
                    expect(await selectedQuestionErrorAlertShown(page, "comments")).toBe(false);
                  },
                  async () => {
                    await firstFault?.stop();
                  }
                );
                expect(
                  await hasActiveDecodeControls(page),
                  "stopping the first control removes its fallback entries and used flags"
                ).toBe(false);
                const keptDocument = await page.evaluateHandle(() => window.document);
                await firstResponses.settled();
                const secondFrom = markSelectedQuestionResponses(firstResponses);
                const firstWindow = selectedQuestionResponseWindow(
                  firstResponses,
                  { accepted: 0, requested: 0, failed: 0, unreadable: 0 },
                  secondFrom
                );
                const secondResponses = selectedQuestionResponseWindow(firstResponses, secondFrom);
                await expect(
                  assertSelectedQuestionLinks(firstWindow, fixture, null)
                ).rejects.toThrow("decode failure");
                console.info(
                  "selected-question control two-fixture-isolation: first fixture's own token used and decode failure rejected"
                );
                let secondFault:
                  | Awaited<ReturnType<typeof installSelectedQuestionFault>>
                  | undefined;
                await releaseAfter(
                  async () => {
                    secondFault = await installSelectedQuestionFault(
                      page,
                      secondFixture,
                      "malformed",
                      true
                    );
                    await navigateInApp(page, `/issues/${secondFixture.issue}/conversation`);
                    expect(
                      await keptDocument.evaluate((kept) => kept === window.document),
                      "both sequential fixtures run in the same browser document"
                    ).toBe(true);
                    const secondBodies = await selectedQuestionBodies(page, secondFixture);
                    await expectNothingLater(page, traffic, () =>
                      expectSelectedQuestionText(secondBodies, secondFixture, false)
                    );
                    const secondObs = await secondFault.decodeObservation();
                    expect(
                      secondObs?.registered.length,
                      "the second fixture registered its own decode token"
                    ).toBeGreaterThan(0);
                    expect(
                      secondObs?.used,
                      "the second fixture consumed its own decode token"
                    ).toEqual(secondObs?.registered);
                    expect(await selectedQuestionErrorAlertShown(page, "comments")).toBe(false);
                    await expect(
                      assertSelectedQuestionLinks(secondResponses, secondFixture, null)
                    ).rejects.toThrow("decode failure");
                    console.info(
                      "selected-question control two-fixture-isolation: second fixture's own token used and decode failure rejected in the same document"
                    );
                  },
                  async () => {
                    await secondFault?.stop();
                  }
                );
                expect(
                  await hasActiveDecodeControls(page),
                  "stopping the second control leaves no active fallback or used flag"
                ).toBe(false);
                console.info(
                  "selected-question control two-fixture-isolation: both controls released; no decode state"
                );
              },
              () =>
                releaseAll([
                  () => firstResponses.settled(),
                  async () => {
                    firstResponses.stop();
                  },
                ])
            );
          },
          () =>
            releaseAll([
              async () => {
                await context.close();
              },
              () => selectQuestionDocument(secondFixture, secondFixture.document),
            ])
        );
      });
    },
    () =>
      releaseAll([
        async () => {
          if (reserved) await setSelectedQuestionReserved(target, false);
        },
        () => selectQuestionDocument(fixture, fixture.document),
      ])
  );
});

for (const form of SELECTED_QUESTION_FORMS) {
  // SLOW(>=2s): both readers consume a real source through its body, quotation or derived renderer across selection changes.
  test(`a reply that is only a #id: ${form} preserves the selected destination or the complete unlinked words`, async ({
    browser,
  }, testInfo) => {
    await createProject({ key: "CORE", name: "Core" });
    const fixture = await seedSelectedQuestionSurface(form);
    const phases =
      fixture.anchorTable === undefined
        ? (["readable", "denied", "restored"] as const)
        : (["readable", "missing", "denied", "restored"] as const);
    let reserved = false;
    let missing = false;
    await releaseAfter(
      async () => {
        for (const phase of phases) {
          if (reserved) {
            await setSelectedQuestionSurfaceReserved(fixture, false);
            reserved = false;
          }
          if (missing) {
            await setSelectedQuestionSurfaceMissing(fixture, false);
            missing = false;
          }
          if (phase === "missing") {
            await setSelectedQuestionSurfaceMissing(fixture, true);
            missing = true;
          }
          if (phase === "denied") {
            await setSelectedQuestionSurfaceReserved(fixture, true);
            reserved = true;
          }
          for (const login of ["alice", "bob"]) {
            await test.step(`${login}: ${form}: ${phase}`, async () => {
              const context = await asUser(browser, login);
              await releaseAfter(
                async () => {
                  const page = await context.newPage();
                  const traffic = await watchLoad(page);
                  const responses = watchSelectedQuestionSurface(page, fixture);
                  const linked =
                    phase !== "missing" &&
                    (phase !== "denied" || login === "alice" || form === "earlier-local-choice");
                  await releaseAfter(
                    async () => {
                      await page.goto(selectedQuestionSurfacePath(fixture));
                      const drawn = await selectedQuestionSurfaceBody(page, fixture);
                      await expectNothingLater(page, traffic, () =>
                        expectSelectedQuestionSurfaceText(drawn, fixture, linked)
                      );
                      await responses.assert(linked ? fixture.document : null);
                      if (!linked) {
                        await dropSelectedQuestionTextControl(
                          drawn.body,
                          selectedQuestionSurfaceTextCheck(drawn, fixture, false)
                        );
                        await hideSelectedQuestionReferenceControl(
                          drawn.body,
                          selectedQuestionSurfaceTextCheck(drawn, fixture, false)
                        );
                      }
                    },
                    () =>
                      releaseAll([
                        () =>
                          testInfo.attach(`selected-question-${form}-${phase}-${login}`, {
                            body: JSON.stringify(
                              { fixture, login, observations: responses.evidence(), phase },
                              null,
                              2
                            ),
                            contentType: "application/json",
                          }),
                        async () => {
                          responses.stop();
                        },
                        () => responses.assert(linked ? fixture.document : null),
                      ])
                  );
                },
                async () => {
                  await context.close();
                }
              );
            });
          }
        }
      },
      () =>
        releaseAll([
          async () => {
            if (reserved) await setSelectedQuestionSurfaceReserved(fixture, false);
          },
          async () => {
            if (missing) await setSelectedQuestionSurfaceMissing(fixture, false);
          },
        ])
    );
  });
  for (const exception of [
    "message-body",
    "message-quotation",
    "message-parent-text",
    "associated-ask",
    "earlier-local-choice",
  ].includes(form)
    ? (["denied"] as const)
    : (["missing", "denied"] as const)) {
    for (const faultKind of ["malformed", "transport", "silent-decode"] as const) {
      // SLOW(>=2s): each reader meets a fault captured from this exception form's actual source answer.
      test(`a reply that is only a #id: ${form} ${exception} ${faultKind} keeps errors distinct from no document`, async ({
        browser,
      }, testInfo) => {
        await createProject({ key: "CORE", name: "Core" });
        const fixture = await seedSelectedQuestionSurface(form);
        let changed = false;
        await releaseAfter(
          async () => {
            if (exception === "missing") await setSelectedQuestionSurfaceMissing(fixture, true);
            else await setSelectedQuestionSurfaceReserved(fixture, true);
            changed = true;
            for (const reader of ["alice", "bob"]) {
              const context = await asUser(browser, reader);
              await releaseAfter(
                async () => {
                  const page = await context.newPage();
                  const traffic = await watchLoad(page);
                  const responses = watchSelectedQuestionSurface(page, fixture);
                  let fault:
                    | Awaited<ReturnType<typeof installSelectedQuestionSurfaceFault>>
                    | undefined;
                  await releaseAfter(
                    async () => {
                      fault = await installSelectedQuestionSurfaceFault(page, fixture, faultKind);
                      await page.goto(selectedQuestionSurfacePath(fixture));
                      if (faultKind === "silent-decode") {
                        const drawn = await selectedQuestionSurfaceBody(page, fixture);
                        await expectNothingLater(page, traffic, () =>
                          expectSelectedQuestionSurfaceText(drawn, fixture, false)
                        );
                        const obs = await fault.decodeObservation();
                        expect(
                          obs?.registered.length,
                          "this surface fault installation registered its own decode control"
                        ).toBeGreaterThan(0);
                        expect(
                          obs?.used,
                          "this surface fault installation's exact decode control ran"
                        ).toEqual(obs?.registered);
                        expect(
                          (await selectedQuestionSurfaceFaultProblems(page, fixture)).length,
                          "silently decoding malformed data as named none fails the settled existing-error predicate"
                        ).toBeGreaterThan(0);
                      } else {
                        await expectNothingLater(page, traffic, () =>
                          expectSelectedQuestionSurfaceFault(page, fixture)
                        );
                      }
                      expect(fault.captured.length).toBeGreaterThan(0);
                      await expect(responses.assert(null)).rejects.toThrow(
                        faultKind === "transport" ? "transport failure" : "decode failure"
                      );
                      console.info(
                        `selected-question control ${form}-${exception}-${reader}-${faultKind}: rejected ${faultKind === "transport" ? "transport failure" : "decode failure"} as intentional none`
                      );
                    },
                    () =>
                      releaseAll([
                        () => responses.settled(),
                        () =>
                          testInfo.attach(
                            `selected-question-${form}-${exception}-${faultKind}-${reader}`,
                            {
                              body: JSON.stringify(
                                {
                                  fixture,
                                  capturedActualInputs: fault?.captured,
                                  observations: responses.evidence(),
                                  reader,
                                },
                                null,
                                2
                              ),
                              contentType: "application/json",
                            }
                          ),
                        async () => {
                          await fault?.stop();
                        },
                        async () => {
                          responses.stop();
                        },
                        async () => {
                          await expect(responses.assert(null)).rejects.toThrow(
                            faultKind === "transport" ? "transport failure" : "decode failure"
                          );
                        },
                      ])
                  );
                  expect(
                    await hasActiveDecodeControls(page),
                    "stopping the surface fault clears all active decode fallbacks and used flags"
                  ).toBe(false);
                  console.info(
                    `selected-question control ${form}-${exception}-${reader}-${faultKind}: fault released; no decode state`
                  );
                },
                async () => {
                  await context.close();
                }
              );
            }
          },
          async () => {
            if (changed && exception === "missing")
              await setSelectedQuestionSurfaceMissing(fixture, false);
            if (changed && exception === "denied")
              await setSelectedQuestionSurfaceReserved(fixture, false);
          }
        );
      });
    }
  }
}

// SLOW(>=2s): seeds the shared world, writes five replies to each of four surfaces and reads
test("a reply made only of two issues and an ask draws each inline and no card, and a reply of one of them its card, in the margin, the Inbox thread, a Conversation comment and a Conversation message", async ({
  browser,
}, testInfo) => {
  const world = await seedReferenceWorld();
  const question = world.questions.q2;
  if (question === undefined) {
    throw new Error("setup: the host's spec declares no q2");
  }
  const ask = `dispatch://${world.host.key}/ask/${question.id}`;
  const asker = (await getAsk(question.id)).ask.author;
  const citation = `${world.host.key} · question by ${asker.origin?.session_title ?? asker.id}`;
  const other = `dispatch://${world.other.key}`;
  const several = `${world.target.key} ${other} ${ask}`;
  const replies = await seedReplies(world, [
    several,
    `Beside them: ${several} today.`,
    world.target.key,
    other,
    ask,
  ]);

  const context = await asUser(browser, "alice");
  await releaseAfter(
    async () => {
      const page = await context.newPage();
      await readReplies(page, testInfo.project.name, world, replies, async (drawn) => {
        const [all, beside, target, otherIssue, asked] = drawn;
        if (
          all === undefined ||
          beside === undefined ||
          target === undefined ||
          otherIssue === undefined ||
          asked === undefined
        ) {
          throw new Error("five replies");
        }
        await expectCards(target, [
          { href: `/issues/${world.target.key}`, title: world.target.title },
        ]);
        await expectCards(otherIssue, [
          { href: `/issues/${world.other.key}`, title: world.other.title },
        ]);
        await expectCards(asked, [
          { href: `/issues/${world.host.key}/asks/${question.id}`, title: question.question },
        ]);
        for (const reply of [all, beside]) {
          await expect(reply.getByRole("region", { name: "References" })).toHaveCount(0);
          const body = reply.locator(RENDERED_BODY).first();
          await expectIssueReference(
            body.locator(`a[data-dispatch-ref="dispatch://${world.target.key}"]`),
            world.target
          );
          await expectIssueReference(body.locator(`a[data-dispatch-ref="${other}"]`), world.other);
          await expect(body.locator(`a[data-dispatch-ref="${ask}"]`)).toHaveText(citation);
        }
      });
    },
    async () => {
      await context.close();
    }
  );
});

const PULL_REQUEST = "https://github.com/acme-labs/widgets/pull/7";

// SLOW(>=2s): seeds the shared world, writes two replies to each of four surfaces and reads
test("a reply that is only a GitHub pull request shows its card, and one that is only a person shows none, in the margin, the Inbox thread, a Conversation comment and a Conversation message", async ({
  browser,
}, testInfo) => {
  const world = await seedReferenceWorld();
  const replies = await seedReplies(world, [PULL_REQUEST, PERSON_REFERENCE]);

  const context = await asUser(browser, "alice");
  await releaseAfter(
    async () => {
      const page = await context.newPage();
      await readReplies(page, testInfo.project.name, world, replies, async ([pull, person]) => {
        if (pull === undefined || person === undefined) {
          throw new Error("two replies");
        }
        await expectCards(pull, [{ href: PULL_REQUEST, title: PULL_REQUEST }]);
        await expect(person).toContainText(PERSON_LOGIN);
        await expect(person).not.toContainText(PERSON_REFERENCE);
        await expect(person.getByRole("link", { name: PERSON_LOGIN })).toHaveCount(0);
        await expect(person.getByRole("region", { name: "References" })).toHaveCount(0);
      });
    },
    async () => {
      await context.close();
    }
  );
});

const SLASHED_PULL_REQUEST = "https://github.com/o/r/pull/7/";
const SLASHED_PULL_TITLE = "Read the address past its last slash";
const SLASHED_PULL_BODY = "The card reads the pull request through the issues read.";

// SLOW(>=2s): A load of the Conversation, and the card's GitHub read through Dispatch's proxy.
test("a Conversation message that is only a GitHub pull request's address ending in a slash shows that pull request's card, as GitHub answers it", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Slashed pull request" });
  await seedFakeGithub({
    "o/r": {
      contents: "read",
      installation_id: 707,
      pulls: {
        "7": {
          body: SLASHED_PULL_BODY,
          head_sha: "7".repeat(40),
          state: "open",
          title: SLASHED_PULL_TITLE,
        },
      },
    },
  });
  const message = await createMessage(issue.key, { body: SLASHED_PULL_REQUEST }, referenceAgent);

  const context = await asUser(browser, "alice");
  await releaseAfter(
    async () => {
      const page = await context.newPage();
      await page.goto(`/issues/${issue.key}/conversation`);
      const turn = conversationTurn(page, "message", message.id);
      await expectCards(turn, [{ href: SLASHED_PULL_REQUEST, title: SLASHED_PULL_TITLE }]);
      const card = turn.getByRole("region", { name: "References" }).getByRole("link");
      await expect(card).toContainText(SLASHED_PULL_BODY);
    },
    async () => {
      await context.close();
    }
  );
});

test("a reference to a message reads as its citation inline, and as its text on its card", async ({
  browser,
}) => {
  const world = await seedReferenceWorld();
  const { address, name, title } = world.targets.Message;
  const comment = await createComment(
    world.host.key,
    { body: `Status: ${address} as planned.` },
    referenceAgent
  );
  const only = await createMessage(world.host.key, { body: address }, referenceAgent);

  const context = await asUser(browser, "alice");
  await releaseAfter(
    async () => {
      const page = await context.newPage();
      await page.goto(`/issues/${world.host.key}/conversation`);
      const inline = conversationTurn(page, "comment", comment.id).locator(
        `a[data-dispatch-ref="${address}"]`
      );
      await expect(inline).toHaveText(name);

      const card = conversationTurn(page, "message", only.id)
        .getByRole("region", { name: "References" })
        .getByRole("link");
      await expect(card).toHaveCount(1);
      await expect(card.locator("span").first()).toHaveText(title);
    },
    async () => {
      await context.close();
    }
  );
});
