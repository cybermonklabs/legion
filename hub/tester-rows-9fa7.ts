    // Tester's rows for e6cdd38d (the reviewer's 7cd00fe7 items 1, 2, 4 and part 2's item 6, second
    // case), spliced into the describe "the topics a session follows across a session switch" of
    // registration-retry.test.ts so they use its harness. Each prints a TESTER-ROW line with what
    // it observed before it asserts.
    const TESTER_ROLE_T = "notifications.team.tester-role-t";
    const testerReport = (row: string, got: unknown) =>
      console.log(`TESTER-ROW ${row} ${JSON.stringify(got)}`);
    // Helpers the rebuilt head's file no longer has, as 6c2c29d1's file defined them.
    const REVIEWER = "legion-reviewer";
    const REVIEWS = "notifications.slack.*.C0REVIEWS.message";
    const SHORT_PASSES = { heartbeatMs: 25, passDeadlineMs: 600 };
    const ROLE_SUBJECT = "notifications.slack.T1.C0ALERTS.message";
    const idOf = (query: string) => `ses_${query.replaceAll("-", "_")}`;
    const consumerState = (id: string, follows: Readonly<Record<string, number>>) => ({
      type: "custom",
      customType: CONSUMER_STATE_ENTRY,
      data: { session_id: id, follows },
    });
    const withRoleTopics = async <T,>(topics: Readonly<Record<string, readonly string[]>>, body: () => Promise<T>): Promise<T> => {
      const previous = process.env.ENVOY_ROLE_TOPICS;
      process.env.ENVOY_ROLE_TOPICS = JSON.stringify(topics);
      try {
        return await body();
      } finally {
        if (previous === undefined) delete process.env.ENVOY_ROLE_TOPICS;
        else process.env.ENVOY_ROLE_TOPICS = previous;
      }
    };
    const withRoleTopic = <T,>(body: () => Promise<T>): Promise<T> => withRoleTopics({ [ROLE]: [ROLE_TOPIC] }, body);
    const ignored = (promise: Promise<unknown> | undefined) =>
      promise?.then(
        () => undefined,
        () => undefined
      );

    test.each([
      ["A forks to B continuing the role, then returns", "continues"],
      ["A holds the role with no switch (control)", "stay"],
    ] as const)(
      "tester 1: a configured topic of a role a returning session still holds keeps that session's delivery clock: %s",
      (_case, kind) =>
        inRow(() => {
          const query = `tester-continue-clock-${kind}`;
          const id = idOf(query);
          return withRoleTopic(() =>
            withToolTopics(
              query,
              async (session) => {
                const claimedAt = Date.now();
                await session.tool("envoy_role_set", { role: ROLE });
                await session.reconnect();
                if (kind === "continues") {
                  await session.host.switchTo(`${id}_b`);
                  await session.reconnect();
                }
                const got = await sixtySecondsOn(async () => {
                  if (kind === "continues") await session.host.switchTo(id, "resume");
                  await session.reconnect();
                  return {
                    followed: (await session.followed()).includes(ROLE_TOPIC),
                    storedAt30: await session.frame(
                      ROLE_SUBJECT,
                      `tester-continue-${id}`,
                      new Date(claimedAt + 30_000)
                    ),
                  };
                });
                testerReport(query, got);
                expect(got).toEqual({ followed: true, storedAt30: 1 });
              },
              { transcripts: true }
            )
          );
        })()
    );

    test.each([
      ["the first interest read is unknown", "unknown"],
      ["the first interest read holds the topic (control)", "known"],
    ] as const)(
      "tester 2: a topic a cold session's file clock holds, with no replay copy, keeps that clock across a switch away and back when %s",
      (_case, first) =>
        inRow(() => {
          const query = `tester-cold-file-clock-${first}`;
          const id = idOf(query);
          const fileClock = Date.now() - 120_000;
          return withEnvoyTimings(SHORT_PASSES, () =>
            withToolTopics(
              query,
              async (session) => {
                session.answerReads(id, first === "known" ? [agent(id), OWN] : "unknown");
                await session.host.start();
                await settle();
                await session.host.switchTo(`${id}_b`, "new");
                await settle();
                session.answerReads(id, [agent(id), OWN]);
                await session.host.switchTo(id, "resume");
                await session.reconnect();
                const got = {
                  followed: (await session.followed()).includes(OWN),
                  shown: await session.frame(OWN, `tester-cold-${id}`, new Date(fileClock + 60_000)),
                };
                testerReport(query, got);
                expect(got).toEqual({ followed: true, shown: 1 });
              },
              {
                records: { [id]: [consumerState(id, { [OWN]: fileClock })] },
                rows: true,
                started: false,
                drop: (customType: string) => customType === CONSUMER_STATE_ENTRY,
              }
            )
          );
        })()
    );

    test.each([
      ["the listener refuses the role's topic", "refused"],
      ["the listener accepts it (control)", "accept"],
    ] as const)(
      "tester 4: after A->B->A with the role continuing, A sends no new registration of its role's topic and gets no second notice: %s",
      (_case, answer) =>
        inRow(() => {
          const query = `tester-continue-refused-${answer}`;
          const id = idOf(query);
          const next = `${id}_b`;
          return withRoleTopics({ [ROLE]: [TESTER_ROLE_T] }, () =>
            withToolTopics(
              query,
              async (session) => {
                session.answerAll(TESTER_ROLE_T, answer);
                await session.tool("envoy_role_set", { role: ROLE });
                await session.reconnect();
                const noticesFirst = session.notices(TESTER_ROLE_T);
                await session.host.switchTo(next);
                await session.reconnect();
                const noticesBeforeReturn = session.notices(TESTER_ROLE_T);
                const from = session.received.length;
                await session.host.switchTo(id, "resume");
                await session.reconnect();
                await session.reconnect();
                const got = {
                  noticesFirst,
                  aCarriesTAfterReturn: registrationsOf(session, id, from).some((topics) =>
                    topics.includes(TESTER_ROLE_T)
                  ),
                  noticesAfterReturn: session.notices(TESTER_ROLE_T) - noticesBeforeReturn,
                  aFollowsT: (await session.followed()).includes(TESTER_ROLE_T),
                };
                testerReport(query, got);
                expect(got).toEqual(
                  answer === "refused"
                    ? { noticesFirst: 1, aCarriesTAfterReturn: false, noticesAfterReturn: 0, aFollowsT: false }
                    : { noticesFirst: 0, aCarriesTAfterReturn: true, noticesAfterReturn: 0, aFollowsT: true }
                );
              },
              { transcripts: true }
            )
          );
        })()
    );

    test.each([
      ["answered after A->B with the host moved back to A before A's rebind", "moved"],
      ["answered within the session's own visit (control)", "stay"],
    ] as const)(
      "tester 6b: a session's first role claim %s is taken only within the visit that made it",
      (_case, kind) =>
        inRow(() => {
          const query = `tester-first-claim-moved-${kind}`;
          const id = idOf(query);
          const next = `${id}_b`;
          return withRoleTopics({ [REVIEWER]: [REVIEWS] }, () =>
            withToolTopics(
              query,
              async (session) => {
                const claim = session.holdClaim();
                const claiming = ignored(session.tool("envoy_role_set", { role: REVIEWER }));
                await until("the session's claim at the listener", rowProbe(() => claim.arrived()));
                const from = session.received.length;
                let forked: Promise<unknown> | undefined;
                if (kind === "moved") {
                  forked = ignored(session.host.switchTo(next, "new"));
                  await until(
                    "the next session's first registration",
                    rowProbe(() => registrationsOf(session, next, from).length > 0)
                  );
                  session.host.moveTo(id);
                }
                claim.release();
                await claiming;
                await forked;
                await settle();
                if (kind === "moved") await session.host.switchTo(id, "resume");
                await session.reconnect();
                const taken = kind === "stay";
                const got = {
                  followed: (await session.followed()).includes(REVIEWS),
                  carried: registrationsOf(session, id, from).some((topics) => topics.includes(REVIEWS)),
                };
                testerReport(query, got);
                expect(got).toEqual({ followed: taken, carried: taken });
              },
              { transcripts: true }
            )
          );
        })()
    );

    test.each([
      ["a fork continuing the role while the same-role claim waits", "fork"],
      ["no switch (control)", "stay"],
    ] as const)(
      "tester 3a: a plugin notice asked for while a same-role claim waits is registered for the session that holds the role: %s",
      (_case, kind) =>
        inRow(() => {
          const query = `tester-notice-claim-${kind}`;
          const id = idOf(query);
          const next = `${id}_b`;
          return withRoleTopic(() =>
            withToolTopics(
              query,
              async (session) => {
                await session.tool("envoy_role_set", { role: ROLE });
                await session.reconnect();
                const claim = session.holdClaim();
                const claiming = ignored(session.tool("envoy_role_set", { role: ROLE }));
                await until("the same-role claim at the listener", rowProbe(() => claim.arrived()));
                const noticing = ignored(subscribeLegionNotice(id, NOTICE, session.host.context, ROLE));
                await settle();
                const from = session.received.length;
                let forked: Promise<unknown> | undefined;
                if (kind === "fork") forked = ignored(session.host.switchTo(next));
                await settle();
                claim.release();
                await claiming;
                await noticing;
                await forked;
                await session.reconnect();
                const holder = kind === "fork" ? next : id;
                const got = {
                  holderFollowsNotice: (await session.followed()).includes(NOTICE),
                  holderCarriesNotice: registrationsOf(session, holder, from).some((topics) => topics.includes(NOTICE)),
                };
                testerReport(query, got);
                expect(got).toEqual({ holderFollowsNotice: true, holderCarriesNotice: true });
              },
              { transcripts: true }
            )
          );
        })()
    );

    test.each([
      ["a fork continuing the role before the registration fails", "fork"],
      ["no switch (control)", "stay"],
    ] as const)(
      "tester 3b: a plugin notice whose registration fails leaves the session holding the role without it: %s",
      (_case, kind) =>
        inRow(() => {
          const query = `tester-notice-failed-${kind}`;
          const id = idOf(query);
          const next = `${id}_b`;
          return withRoleTopic(() =>
            withToolTopics(
              query,
              async (session) => {
                await session.tool("envoy_role_set", { role: ROLE });
                await session.reconnect();
                const held = session.hold(NOTICE, () => "unavailable");
                const noticing = ignored(subscribeLegionNotice(id, NOTICE, session.host.context, ROLE));
                await until("the notice's registration at the listener", rowProbe(() => held.at() >= 0));
                session.answerAll(NOTICE, "unavailable");
                let forked: Promise<unknown> | undefined;
                if (kind === "fork") forked = ignored(session.host.switchTo(next));
                await settle();
                held.release();
                await noticing;
                await forked;
                await settle();
                session.answerAll(NOTICE, "accept");
                const from = session.received.length;
                await session.reconnect();
                const holder = kind === "fork" ? next : id;
                const got = {
                  holderFollowsNotice: (await session.followed()).includes(NOTICE),
                  holderCarriesNoticeLater: registrationsOf(session, holder, from).some((topics) => topics.includes(NOTICE)),
                };
                testerReport(query, got);
                expect(got).toEqual({ holderFollowsNotice: false, holderCarriesNoticeLater: false });
              },
              { transcripts: true }
            )
          );
        })()
    );

    test(
      "tester 2c: a topic a cold session's file clock holds is dropped when the first interest read answers a row without it",
      inRow(() => {
        const query = "tester-cold-ruled-out";
        const id = idOf(query);
        const fileClock = Date.now() - 120_000;
        return withEnvoyTimings(SHORT_PASSES, () =>
          withToolTopics(
            query,
            async (session) => {
              session.answerReads(id, [agent(id)]);
              await session.host.start();
              await session.reconnect();
              const got = {
                followed: (await session.followed()).includes(OWN),
                shown: await session.frame(OWN, `tester-ruled-out-${id}`, new Date(fileClock + 60_000)),
              };
              testerReport(query, got);
              expect(got).toEqual({ followed: false, shown: 0 });
            },
            { records: { [id]: [consumerState(id, { [OWN]: fileClock })] }, rows: true, started: false }
          )
        );
      })
    );

    test.each([
      ["refused (409), answered after A forked to B continuing its role and came back", "returned", "refuse"],
      ["granted, answered after A forked to B continuing its role and came back", "returned", "grant"],
      ["refused (409), answered within A's own visit (control)", "stay", "refuse"],
      ["granted, answered within A's own visit (control)", "stay", "grant"],
    ] as const)(
      "tester 8r: a session holding a role whose claim of another role is %s keeps its role unless that visit's claim was granted",
      (_case, kind, answer) =>
        inRow(() => {
          const query = `tester-claim-refused-${kind}-${answer}`;
          const id = idOf(query);
          const next = `${id}_b`;
          return withRoleTopics({ [ROLE]: [ROLE_TOPIC], [REVIEWER]: [REVIEWS] }, () =>
            withToolTopics(
              query,
              async (session) => {
                await session.tool("envoy_role_set", { role: ROLE });
                await session.reconnect();
                session.answerClaims((sessionID, role) =>
                  role === REVIEWER && answer === "refuse"
                    ? Response.json({ error: `role ${role} is held by ses_tester_other`, role, holder: "ses_tester_other" }, { status: 409 })
                    : claimGranted(sessionID, role)
                );
                const claim = session.holdClaim();
                const claiming = ignored(session.tool("envoy_role_set", { role: REVIEWER }));
                await until("the claim at the listener", rowProbe(() => claim.arrived()));
                const from = session.received.length;
                let forked: Promise<unknown> | undefined;
                let returned: Promise<unknown> | undefined;
                if (kind === "returned") {
                  forked = ignored(session.host.switchTo(next));
                  await until("the next session's first registration", rowProbe(() => registrationsOf(session, next, from).length > 0));
                  returned = ignored(session.host.switchTo(id, "resume"));
                  await settle();
                }
                const unsubscribedFrom = session.unsubscribes.length;
                claim.release();
                await claiming;
                await forked;
                await returned;
                await session.reconnect();
                const followed = await session.followed();
                const aRegistrations = registrationsOf(session, id, from);
                const got = {
                  keepsR: followed.includes(ROLE_TOPIC),
                  takesS: followed.includes(REVIEWS),
                  carriesS: aRegistrations.some((topics) => topics.includes(REVIEWS)),
                  rUnsubscribed: session.unsubscribes.slice(unsubscribedFrom).some(({ sessionID, topics }) => sessionID === id && topics.includes(ROLE_TOPIC)),
                };
                testerReport(query, got);
                const moved = kind === "stay" && answer === "grant";
                expect(got).toEqual({ keepsR: !moved, takesS: moved, carriesS: moved, rUnsubscribed: moved });
              },
              { transcripts: true }
            )
          );
        })()
    );
