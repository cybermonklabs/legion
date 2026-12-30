# Frozen C per-check run-or-carry decision

Head: `b40986ef56c578e16e561fb891a7f379b04260d6`.
Prior observed head: `a284c746e1291d489bf8e5fdcd6be17253790366`; no complete mixed check has a qualifying prior pass.
Authority: spec50 and Verification42.

| Applicable check portion | Decision | Reason from the prior qualifying evidence and product diff |
| --- | --- | --- |
| c-handled relay | run | No prior qualifying check pass. The late-command path failed on a284; held-save, role-end and SQL-cut fixtures were invalid. C changes unwritten frames, host-record delivery, outage coordination, commands and child recovery. |
| c-receipt-time relay, file and SQL | run on private capable runner | No prior qualifying measured workload. A scripted small burst is not the specified production workload. |
| c-lost-record assigned first-merge relay portions | run | No prior complete pass. Takeover, host-record and child/transcript recovery changed; forks, frozen old-Pi and deleted pods still need their own surfaces. |
| c-gaps expired message on relay | run | No prior complete host check pass. Bind the listener currently on main at launch. Listener-only tests supply no c-gaps pass or carry. |
| c-origin relay | run | No prior complete pass. Shared delivery and authority paths changed. Session mail must not consume a later Dispatch identity, including an identity handled by the earlier release. |
| c-take-back applicable Stop portions | run | Prior a284 had the own-picture escape fault; an earlier fixture's wrong outcome could not qualify the repair. Unwritten-frame and Stop handling changed. Include before/after handover, Envoy-still-waiting, direct/session/comment companions and own-picture histories. |
| c-follows relay restart/new pod/new session and assigned role portions | run | No prior complete pass. Registration and record subscriptions changed. Include same-event two sessions, own lists, role outcomes and owed mail. |

No check is proposed as a carry. Old negative controls are eligible only where their fixture/provenance was separately qualified; that is not a product pass carried forward.

The 20 narrow rows already running in workflow 52613586043 are removed from the remainder lists. Do not rerun them inside the remainder.

`c-repeat` on the Pi relay is also RUN at this merge: Verification42 opening expressly assigns it to C. Its SQL note-cut rows are selected; equivalent file-store note cuts need qualification. `c-removal` is not native-only, but its relay runs belong to the small change after the first merge. Native checks and later native portions of mixed checks stay at their approved later changes. Running first-merge relay portions does not pass a mixed check. Separate required surfaces remain: actual kind pods, independent-container SQL fencing and its control, the private receipt workload, and causal controls. Child lifecycle rules assigned after C are not silently added to C; current child identity, repeat warning and store-unanswered behavior remain required.

Independent review: ReadCFinalRunList is reading this decision and the exact current lists/diff before any remainder starts.

Independent reader ReadCFinalRunList found no carry candidate and no duplicate of the narrow rows. It found missing `handled/answer-behind-a-proxy` in both stores, SQL silence at startup/without mail, file-store repeat note cuts, and child repeat-warning/one-minute-store-notice coverage. These remain open. A new reviewer product finding on b409 requires a new C runtime before any full remainder is composed; no remaining b409 list is authorized to launch.

Architect decision b055b155-f51f-4641-8ab7-3e5125eeb899 keeps C runtime b409 and places the inherited queued returned-card Stop repair after C. Ready remainder launched without waiting: plain run52618213561 (tested19bf293c, workflow31e9f4dc;72jobs/119schedules) and held run52618628099 (testede2efe8e4, workflow959d8c07;17jobs/31schedules). Neither launch repeats narrow20. Existing proxy-answer case added both stores. Listener expiry pins exactmain3395b1b2. New corrections run separately when qualified. No result is claimed by these launches.

Narrow run52613586043 finished: all20 schedules pass/complete at tested6c378dd5. All10 exact-head runner qualifications passed with zero type diagnostics and TS2322 control. Raw reader is assessing exact cuts/limits; no mixed-check pass or missing-control credit yet.

Reviewer/implementer now report four C-specific repairs after b409: possible-repeat Stop mark durability; Stop during Dispatch acceptance read releasing the delivery lane; accepted Retry after unsaved refused card carrying R10; and fork rollback counting legacy cards after its first own evidence. Remaining b409 results stand for the b409 revision. At the next frozen head, do not reuse affected acceptance/Stop/read-refusal/later-mail, unsaved-card Retry, or fork rollback/restore outcomes without a new diff-based run/carry decision and independent reader. This is not permission to carry unaffected checks before that exact diff exists.
