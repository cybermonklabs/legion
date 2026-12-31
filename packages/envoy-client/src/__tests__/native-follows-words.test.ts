import { expect, test } from "bun:test";
import type { SessionListResult } from "@legion/contracts/envoy-native";
import {
  answer,
  besidesId,
  changed,
  follow,
  forgotten,
  hostList,
  knownMail,
  type ListAnswer,
  list,
  newFollows,
  nextList,
  remembered,
  saved,
  send,
  signed,
  stored,
  takeAnswer,
  unfollow,
  writeOf,
} from "../../test/native/follows-bench";
import { change, endSent, heartbeat, retryList, signIn } from "../native/follows";
import { saveNews } from "../native/list-save";

test("FO12: an unsaved taken-off notice holds back no unrelated change", () => {
  let state = signed();
  state = heartbeat(
    state,
    state,
    knownMail({
      log_id: "l1",
      list_seq: 10n,
      taken_off: new Map([["closed", ["A"]]]),
    })
  );
  state = change(state, [follow("b", "B")]);
  expect(nextList(state, 0)?.add).toEqual(["B"]);
});

test("rule 7: a slow definite answer retires newer tries and each wish is reported once", () => {
  const first = send(signed([follow("a")]));
  const second = send(retryList(first.state));
  let state = takeAnswer(second.state, first.call, stored(list(11, ["a"])), 0, () => 0);
  expect(state.news[0]?.news.answered).toEqual(["a"]);
  state = saved(state);
  expect(besidesId(takeAnswer(state, second.call, stored(list(12, ["a"])), 0, () => 0))).toEqual(
    besidesId(state)
  );
  expect(state.base?.list_seq).toBe(11n);
  expect(state.news).toEqual([]);
});

test("rule 6: a same-rights sign-in keeps the first list and a rights-only list is no program start", () => {
  const state = signed();
  expect(signIn(state, "start").firstList).toEqual(state.firstList);
  expect(nextList(signIn(state, "rights"), 0)).toMatchObject({ start: false, add: [], remove: [] });
});

test("rule 6: another same-rights sign-in never raises the first-list threshold", () => {
  const state = saved(answer(signIn(signed(), "start"), stored(list(20))));
  expect(state.firstList).toEqual({ log_id: "l1", list_seq: 10n, write: writeOf(10) });
});

test("FO11: the refusal of a repeated request reaches the host only once", () => {
  const first = send(signed([follow("a")]));
  const second = send(retryList(first.state));
  let state = saved(
    takeAnswer(
      second.state,
      first.call,
      {
        status: "stored",
        list: list(11),
        refused: [{ topic: "a", reason: "unknown_reason" }],
        added: [],
      },
      0,
      () => 0
    )
  );
  state = takeAnswer(
    state,
    second.call,
    {
      status: "stored",
      list: list(11),
      refused: [{ topic: "a", reason: "unknown_reason" }],
      added: [],
    },
    0,
    () => 0
  );
  expect(state.news).toEqual([]);
});

test("FO11: a refused follow is replayed after a crash before saving and never after saving", () => {
  const pending = follow("a", "A");
  let state = answer(signed([pending]), {
    status: "stored",
    list: list(11),
    refused: [{ topic: "A", reason: "future_refusal", instead: "B" }],
    added: [],
  });
  expect(state.news[0]?.news.refused).toEqual([
    { topic: "A", reason: "future_refusal", instead: "B" },
  ]);
  const beforeSave = signed([pending]);
  expect(nextList(beforeSave, 0)?.add).toEqual(["A"]);
  state = saved(state);
  const afterSave = signed([...state.changes.values()]);
  expect(nextList(afterSave, 0)).toBeUndefined();
});

test("FO7: a repeated single-follow size refusal is reported only once", () => {
  const first = send(signed([follow("a")]));
  const second = send(retryList(first.state));
  let state = saved(takeAnswer(second.state, first.call, "list_too_large", 0, () => 0));
  state = takeAnswer(state, second.call, "list_too_large", 0, () => 0);
  expect(state.news).toEqual([]);
});

test("rule 14: no late list answer counts after the end has gone out", () => {
  const pending = send(signed([follow("a")]));
  const state = endSent(pending.state);
  const answers: readonly ListAnswer[] = [
    stored(list(20, ["a"])),
    changed(list(21, ["other"])),
    { status: "no_list", last_write: null },
    "list_too_large",
  ];
  for (const answer of answers) {
    expect(takeAnswer(state, pending.call, answer, 0, () => 0)).toBe(state);
    expect(nextList(state, 0)).toBeUndefined();
  }
});

test("rule 10: external topic changes survive a failed save and a crash and are not named as saved", () => {
  const options = {
    changes: [],
    isNew: false,
    savedList: hostList(["T", "U"]),
  };
  const next = answer(newFollows(options), changed(list(20, ["U", "remote"])));
  const news = next.news[0];
  expect(news?.news.takenOff).toEqual([{ topic: "T", reason: "changed_elsewhere" }]);
  expect(news?.news.takenOn).toEqual([{ topic: "remote", reason: "changed_elsewhere" }]);
  expect(news?.news.list?.topics).toEqual(["U", "remote"]);
  expect(saveNews(next, -1)).toBe(next);
  expect(next.news[0]).toBe(news);
  const restarted = answer(newFollows(options), changed(list(20, ["U", "remote"])));
  expect(restarted.news[0]?.news).toEqual(news?.news);
  const repeated = answer(next, changed(list(20, ["U", "remote"])));
  expect(repeated.news.flatMap((entry) => entry.news.takenOff)).toEqual([
    { topic: "T", reason: "changed_elsewhere" },
  ]);
  expect(repeated.news.flatMap((entry) => entry.news.takenOn)).toEqual([
    { topic: "remote", reason: "changed_elsewhere" },
  ]);
  let state = saved(next);
  expect(state.saved.size).toBe(0);
  expect(nextList(state, 0)?.saved).toEqual([]);
  state = answer(state, stored(list(21, ["U", "remote"])));
  expect(state.news.flatMap((entry) => [...entry.news.takenOn, ...entry.news.takenOff])).toEqual(
    []
  );
  state = saved(state);
  state = answer(signIn(state, "start"), changed(list(22, ["U", "remote"])));
  expect(state.news.flatMap((entry) => [...entry.news.takenOn, ...entry.news.takenOff])).toEqual(
    []
  );
});

test("rule 10: our own added and removed topics are not changes made elsewhere", () => {
  const options = {
    changes: [],
    isNew: false,
    savedList: hostList(),
  };
  let state = saved(answer(newFollows(options), stored(list(11, ["T"]))));
  state = answer(
    change(state, [unfollow("end-t", "T"), follow("u", "U")]),
    stored(list(12, ["U"]))
  );
  expect(state.news[0]?.news.takenOff).toEqual([]);
  expect(state.news[0]?.news.takenOn).toEqual([]);
  state = saved(state);
  state = answer(signIn(state, "start"), changed(list(13, ["U"])));
  expect(state.news.flatMap((entry) => [...entry.news.takenOn, ...entry.news.takenOff])).toEqual(
    []
  );
});

test("FO8: no addition is named as saved after the host saves its news, and a move is told once", () => {
  let state = answer(remembered(hostList([], 9n)), {
    status: "stored",
    list: list(10, ["moved", "remote"]),
    refused: [],
    added: ["moved"],
  });
  expect(state.news[0]?.news.takenOn).toEqual([
    { topic: "moved", reason: "move" },
    { topic: "remote", reason: "changed_elsewhere" },
  ]);
  expect(state.saved.size).toBe(0);
  state = saved(state);
  expect(nextList(state, 0)).toBeUndefined();
  state = change(state, [follow("x", "X")]);
  state = saved(answer(state, stored(list(11, ["moved", "remote", "X"]))));
  expect(state.news.flatMap((entry) => entry.news.takenOn)).toEqual([]);
  expect(state.saved.size).toBe(0);
});

test("rule 10: a follow whose answer was lost is not told as changed elsewhere", () => {
  const both = changed(list(11, ["T", "X"]));
  const restarted = answer(remembered(hostList(), { changes: [follow("x", "X")] }), both);
  expect(restarted.news[0]?.news.takenOn).toEqual([]);
  const overtaken = remembered(hostList(), { changes: [follow("x", "X"), unfollow("end-x", "X")] });
  expect(answer(overtaken, both).news[0]?.news.takenOn).toEqual([]);
});

test("FO12: a topic that the service took off is not told again as changed elsewhere", () => {
  let state = remembered(hostList(["T1", "T2"]));
  state = saved(answer(state, stored(list(10, ["T1", "T2"]))));
  state = heartbeat(
    state,
    state,
    knownMail({
      log_id: "l1",
      list_seq: 10n,
      taken_off: new Map([["private_project", ["T1"]]]),
    })
  );
  const unsaved = answer(change(state, [follow("t3", "T3")]), stored(list(11, ["T2", "T3"])));
  expect(unsaved.news.flatMap((entry) => entry.news.takenOff)).toEqual([
    { topic: "T1", reason: "private_project" },
  ]);
  state = answer(change(saved(state), [follow("t3", "T3")]), stored(list(11, ["T2", "T3"])));
  expect(state.news.flatMap((entry) => entry.news.takenOff)).toEqual([]);
});

test("rule 10: an unfollow alone cannot explain a topic newly present in another list", () => {
  const state = answer(
    remembered(hostList([]), { changes: [unfollow("end-x", "X")] }),
    changed(list(11, ["X"]))
  );
  expect(state.news[0]?.news.takenOn).toEqual([{ topic: "X", reason: "changed_elsewhere" }]);
});

test("rule 10: a waiting end explains a topic that is gone, also below a newer follow, and a follow alone does not", () => {
  const unanswered = answer(
    remembered(hostList(["X"]), { changes: [follow("follow-x", "X")] }),
    changed(list(11))
  );
  expect(unanswered.news[0]?.news.takenOff).toEqual([{ topic: "X", reason: "changed_elsewhere" }]);
  const explained = answer(
    remembered(hostList(["X"]), { changes: [unfollow("end-x", "X"), follow("follow-x", "X")] }),
    changed(list(11))
  );
  expect(explained.news[0]?.news.takenOff).toEqual([]);
});

test("rule 7: a word about the session's last move reaches the host without any other news", () => {
  const state = answer(signIn(signed(), "start"), {
    status: "stored",
    list: list(),
    refused: [],
    added: [],
    path_change_saved: "move-7",
  });
  expect(state.news.map(({ news }) => news.pathChangeSaved)).toEqual(["move-7"]);
});

test("FO14: a newer host wish stays above a generated deferred follow", () => {
  const restoring = forgotten(remembered());
  const whole = send(restoring);
  let state = change(whole.state, [unfollow("end-t", "T")]);
  state = takeAnswer(
    state,
    whole.call,
    {
      status: "stored",
      list: list(11),
      refused: [],
      added: [],
      later: { topics: ["T"], retry_after_ms: 30000 },
    },
    0,
    () => 0
  );
  expect(state.news[0]?.news.changes).toBeUndefined();
  expect(nextList(state, 0)?.remove).toEqual(["T"]);
  state = answer(state, stored(list(12)));
  expect(state.news.at(-1)?.news.answered).toEqual(["end-t"]);
});

test("FO15: a saved move word goes unchanged on each start and on no ordinary change", () => {
  let state = newFollows({ changes: [], isNew: false, pathChangeSaved: "move-7" });
  expect(nextList(state, 0)?.path_change_saved).toBe("move-7");
  const answered: SessionListResult = {
    status: "stored",
    list: list(),
    added: [],
    refused: [],
    path_change_saved: "move-8",
  };
  state = saved(answer(state, answered));
  expect(nextList(signIn(state, "start"), 0)?.path_change_saved).toBe("move-8");
  expect(nextList(change(state, [follow("a")]), 0)?.path_change_saved).toBeUndefined();
});

test("FO1: a start without a change sends one sign-in and then nothing", () => {
  const state = newFollows({ changes: [], isNew: false });
  expect(nextList(state, 0)).toMatchObject({ start: true, whole: false, add: [], remove: [] });
  expect(nextList(saved(answer(state, stored())), 0)).toBeUndefined();
});

test("FO7: a follow that is too long alone is told and stays away at the next start", () => {
  const state = answer(signed([follow("a", "A")]), "list_too_large");
  expect(state.news[0]?.news.refused).toEqual([{ topic: "A", reason: "list_too_large" }]);
  const kept = saved(state);
  expect(nextList(kept, 0)).toBeUndefined();
  expect(nextList(signed([...kept.changes.values()]), 0)).toBeUndefined();
});

test("rule 10: a topic that a list of another log lacks is told as gone, and its waiting follow goes out", () => {
  let state = remembered(hostList(["T", "U"]), { changes: [follow("t", "T")] });
  state = answer(state, changed(list(3, [], "l2")));
  expect(state.news.at(-1)?.news.takenOff).toEqual([
    { topic: "T", reason: "changed_elsewhere" },
    { topic: "U", reason: "changed_elsewhere" },
  ]);
  state = saved(answer(saved(state), stored(list(4, [], "l2"))));
  expect(nextList(state, 0)?.add).toEqual(["T"]);
});

test("FO12: a word whose heartbeat answer was lost comes once with a later list", () => {
  const value = { ...list(11), taken_off: new Map([["closed", ["A"]]]) };
  let state = answer(change(signed(), [follow("b", "B")]), stored(value));
  expect(state.news[0]?.news.takenOff).toEqual([{ topic: "A", reason: "closed" }]);
  state = saved(state);
  expect(nextList(state, 0)).toMatchObject({ add: [], saved: ["A"] });
  expect(saved(answer(state, stored(list(12)))).saved.size).toBe(0);
});

test("EN3: the id by which the list ends is that of the newest sign-in", () => {
  const state = saved(answer(signIn(signed(), "start"), stored(list(11))));
  expect(state.newestList?.id).toBe("list-11");
});

test("FO14: an end made while the generated follow is being saved stays the newer wish", () => {
  let state = forgotten(remembered());
  state = answer(state, {
    status: "stored",
    list: list(11),
    refused: [],
    added: [],
    later: { topics: ["T"], retry_after_ms: 30000 },
  });
  expect(state.news[0]?.news.changes).toEqual([{ id: "list-11/T", topic: "T", kind: "follow" }]);
  state = change(state, [unfollow("end-t", "T")]);
  state = saved(state);
  expect(nextList(state, 0)?.remove).toEqual(["T"]);
  state = answer(state, stored(list(12)));
  expect(state.news[0]?.news.answered).toEqual(["list-11/T", "end-t"]);
});
