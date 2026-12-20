#!/usr/bin/env python3
"""Usage: claim-mutations.py <head, 40 hex> [--repo DIR] [--controls DIR] [--plants DIR]

For each single-file patch in --plants, applies it to <head>:<file> with GNU patch at fuzz 0,
writes the mutant to <controls>/mutations/<id>/<basename>, and adds or replaces (by id) its
claim-plant row in <controls>/data/mutations.tsv. Every other row is written back as it was read.
A patch that changes more than one file is skipped: such plants are planted-head arms of the
control manifest, not mutations.
"""

import argparse
import difflib
import hashlib
import os
import re
import subprocess
import sys
import tempfile
import unicodedata

COLUMNS = ["id", "kind", "head", "file", "line", "file_sha256", "mutant_sha256", "test",
           "failure_text", "test_file", "test_file_sha256", "outcome", "change"]

LISTENER = "packages/envoy/cmd/listener/"
BUS = "packages/envoy/internal/bus/"
TESTWAIT = "packages/envoy/internal/testwait/testwait.go"
CLOCKTEST = "packages/envoy/internal/clock/clocktest/clocktest.go"
GRACE = "TestARelaySocketWhoseClientReadsNothingClosesWithinTheGrace"
GRACE_ROWS = [(LISTENER + "relay_socket_test.go", '{name: "a revoke"'),
              (LISTENER + "relay_socket_test.go", '{name: "the listener\'s stop"'),
              (TESTWAIT, '"testwait: %s: gave up waiting for %s %s"')]
NONE_FRAME = (LISTENER + "relay_socket_fixture_test.go", '"%s: the socket sent %s within %s, want nothing"')

# failure is the fixed prefix of what the test prints when the plant fails it: the text up to the
# first value the plant does not fix. anchors are the source fragments that text is built from; a
# head that lacks one has moved the text, and the row would name a failure the test cannot print.
PLANTS = {
    "claim-api413-early-check-drops-header": dict(
        test="TestAMessageNATSCannotTakeWholeIs413BeforeTheBusIsAskedWhateverIsLeftOfTheDeadline",
        test_file=LISTENER + "api_test.go",
        failure="a publish within the bound but for its header, from a sender at its limit, its deadline live: "
                "status = 429, want 413 naming the server's max payload",
        anchors=[(LISTENER + "api_test.go", '"a publish within the bound but for its header, from a sender at its limit"'),
                 (LISTENER + "api_test.go", 'added.name+", its deadline live"'),
                 (LISTENER + "api_test.go", '"%s: status = %d, want 413 naming the server\'s max payload; body = %.300s"')],
        change="tooLargeUnder stops counting the Nats-Msg-Id header, so the header band reaches the sender limit's 429"),
    "claim-start-wait-holds-refused-read": dict(
        test="TestAStartGoesOnAtOnceOverAKnownSessionBucketTheServerRefuses",
        test_file=LISTENER + "missing_buckets_known_grant_test.go",
        failure="the wait took",
        anchors=[(LISTENER + "missing_buckets_known_grant_test.go",
                  '"the wait took %s over a known-session bucket the server refuses, every other bucket there, want within %s: the refusal ends the read"')],
        change="the start's wait reads the known-session bucket and, when the read is refused, waits 10 s; the wait's 2 s bound must fail it"),
    "claim-probe-header-filter-removed": dict(
        test="TestAProbeOfASocketIsNeitherForwardedNorAnswered",
        test_file=LISTENER + "relay_socket_test.go",
        failure="a message carrying the probe's header under a relay receipt: the socket sent",
        anchors=[(LISTENER + "relay_socket_test.go", '"a message carrying the probe\'s header under a relay receipt"'), NONE_FRAME],
        change="forward drops the probe header's filter, so a probe-header message under a relay receipt is forwarded"),
    "claim-probe-all-three-steps-removed": dict(
        test="TestAProbeOfASocketIsNeitherForwardedNorAnswered",
        test_file=LISTENER + "relay_socket_test.go",
        failure="the connection probe: the socket sent",
        anchors=[(LISTENER + "relay_socket_test.go", 'client.none(500*time.Millisecond, "the connection probe")'), NONE_FRAME],
        change="forward keeps none of the probe header's filter, the stray reply filter and the edge's rule; "
               "the same plant is the live control of TestAProbeOfASocketSessionReadsConnected on the hosted route"),
    "claim-M-584-drop": dict(
        test=GRACE,
        test_file=LISTENER + "relay_socket_test.go",
        failure=f"testwait: {GRACE}/a_revoke: gave up waiting for the client's read to end, with the frame's write still held",
        anchors=GRACE_ROWS + [(LISTENER + "relay_socket_test.go", '"the client\'s read to end, with the frame\'s write still held"')],
        change="#7985's M-584-drop: after a failed close write, end drops the connection on the sockets' clock (prints FORCED M-584-drop)"),
    "claim-M-584-lock": dict(
        test=GRACE,
        test_file=LISTENER + "relay_socket_test.go",
        failure=f"testwait: {GRACE}/a_revoke: gave up waiting for the socket's close write",
        anchors=GRACE_ROWS + [(LISTENER + "relay_socket_test.go", '"the socket\'s close write"')],
        change="#7985's M-584-lock: end takes the data writers' lock before its close write (prints FORCED M-584-lock)"),
    "claim-M-584-ping": dict(
        test=GRACE,
        test_file=LISTENER + "relay_socket_test.go",
        failure=f"testwait: {GRACE}/a_revoke: gave up waiting for the socket's next check, armed once the first one's work "
                "has returned (at least 1 timers armed on the fake clock)",
        anchors=GRACE_ROWS + [(LISTENER + "relay_socket_test.go", '"the socket\'s next check, armed once the first one\'s work has returned"'),
                              (CLOCKTEST, '"%s (at least %d timers armed on the fake clock)"')],
        change="#7985's M-584-ping: ping writes in line on the watch's goroutine (prints FORCED M-584-ping)"),
    "claim-M-584-stop": dict(
        test=GRACE,
        test_file=LISTENER + "relay_socket_test.go",
        failure=f"testwait: {GRACE}/the_listener's_stop: gave up waiting for the listener's stop to return, with the frame's write still held",
        anchors=GRACE_ROWS + [(LISTENER + "relay_socket_test.go", '"the listener\'s stop to return, with the frame\'s write still held"')],
        change="#7985's M-584-stop: stop waits for each socket's pump (prints FORCED M-584-stop)"),
    "claim-reply-grant-admits-inboxes": dict(
        test="TestAnotherSessionsDoneMovesNoFrameAndTheSessionIsStillDeliveredIt",
        test_file=LISTENER + "session_relay_reply_session_test.go",
        failure="s1's done on s2's reply subject",
        anchors=[(LISTENER + "session_relay_reply_session_test.go",
                  '"s1\'s done on s2\'s reply subject %s acknowledged s2\'s frame (seq %d) away')],
        change="test side: s1's rendered grant also publishes _INBOX.>, so its done on s2's reply subject reaches the relay"),
    "claim-reply-forgery-any-session": dict(
        test="TestAnotherSessionsDoneMovesNoFrameAndTheSessionIsStillDeliveredIt",
        test_file=LISTENER + "session_relay_reply_session_test.go",
        failure="s1's done on",
        anchors=[(LISTENER + "session_relay_reply_session_test.go",
                  '"s1\'s done on %s, its own prefix carrying s2\'s frame token, acknowledged s2\'s frame (seq %d) away')],
        change="child: onReply moves a frame whatever session the reply names; ENVOY_TEST_GO_OVERLAY must carry the overlay into the envoy-listener build"),
    "claim-forward-check-after-subscribe-unended": dict(
        test="TestAForwardPastThePhysicalLimitIsRefusedWhateverItsWindow",
        test_file=BUS + "publish_physical_payload_test.go",
        failure="the forwards' connection holds",
        anchors=[(BUS + "publish_physical_payload_test.go",
                  '"the forwards\' connection holds %d subscriptions after the refused forwards, %d before them; want them as they were"')],
        change="startStoredForward checks the size after SubscribeSync and returns without ending the inbox"),
    "claim-request-check-after-subscribe-unended": dict(
        test="TestAWindowRequestPastThePhysicalLimitIsRefusedBeforeItsHandshakeWait",
        test_file=BUS + "window_size_check_test.go",
        failure="the connection holds",
        anchors=[(BUS + "window_size_check_test.go",
                  '"the connection holds %d subscriptions after the refused request, want %d: the refused request left an inbox subscribed"')],
        change="window.request checks the size after ChanSubscribe and returns without ending the inbox"),
    "claim-send-deadline-read-after-write": dict(
        test="TestAWindowSendWhoseDeadlinePassesDuringItsSizeCheckWritesNothing",
        test_file=BUS + "window_size_check_test.go",
        failure="the stream holds",
        anchors=[(BUS + "window_size_check_test.go",
                  '"the stream holds %d messages on %s once it stored the marker, want the marker alone: the send past the window\'s deadline was written"')],
        change="window.send reads its deadline after the size read only once sendJetStream has written the message"),
    "claim-w1-plant-aftersub-rebound": dict(
        test="TestEverySendRefusesAMessagePastTheMaxPayloadBeforeItWaitsOrReadsItsContext",
        test_file=BUS + "every_send_payload_test.go",
        failure="refused request subscribed before its size check: account num_inserts =",
        anchors=[(BUS + "every_send_payload_test.go",
                  '"refused request subscribed before its size check: account num_inserts = %d, want unchanged %d"')],
        change="W1's plant-aftersub: window.request subscribes before its size verdict and ends the inbox on each refusal"),
    "claim-w1-plant-sizefirst": dict(
        test="TestEverySendRefusesAMessagePastTheMaxPayloadBeforeItWaitsOrReadsItsContext",
        test_file=BUS + "every_send_payload_test.go",
        failure="oversized send on a window pinned-then-spent =",
        anchors=[(BUS + "every_send_payload_test.go",
                  '"oversized send on a window %s = %v, want ErrWindowDeadline without ErrTooLarge or ErrRefused"'),
                 (BUS + "every_send_payload_test.go", '"pinned-then-spent"')],
        change="W1's plant-sizefirst: window.request answers its size check before it reads the deadline of its pinned window"),
    "claim-w1-plant-hdr": dict(
        test="TestEverySendRefusesAMessagePastTheMaxPayloadBeforeItWaitsOrReadsItsContext",
        test_file=BUS + "every_send_payload_test.go",
        failure="refused request subscribed before its size check: account num_inserts =",
        anchors=[(BUS + "every_send_payload_test.go",
                  '"refused request subscribed before its size check: account num_inserts = %d, want unchanged %d"')],
        change="W1's plant-hdr: window.request weighs its message without the Nats-Msg-Id and Nats-Expected-Stream headers it sends"),
}


class Failure(Exception):
    pass


def sha256(data):
    return hashlib.sha256(data).hexdigest()


def git_file(repo, head, path):
    shown = subprocess.run(["git", "-C", repo, "show", f"{head}:{path}"], capture_output=True)
    if shown.returncode != 0:
        raise Failure(f"{path} at {head}: {shown.stderr.decode().strip()}")
    return shown.stdout


def go_space(ch):
    if ord(ch) <= 0xFF:
        return ch in "\t\n\v\f\r \x85\xa0"
    return unicodedata.category(ch) == "Zs" or ch in "\u2028\u2029"


def go_tsv_field(field):
    """One field as Go's encoding/csv Writer writes it with Comma '\\t' and UseCRLF false."""
    needs = field != "" and (field == "\\." or any(c in field for c in "\n\r\"\t") or go_space(field[0]))
    return '"' + field.replace('"', '""') + '"' if needs else field


def go_tsv(records):
    return "".join("\t".join(go_tsv_field(f) for f in record) + "\n" for record in records)


def go_tsv_parse(text):
    """Records as Go's encoding/csv Reader with Comma '\\t' reads them; LazyQuotes is false."""
    records, record, field, i, n = [], [], [], 0, len(text)
    while i < n:
        if text[i] == '"':
            i += 1
            while True:
                if i >= n:
                    raise Failure("mutations.tsv: an unclosed quoted field")
                if text[i] == '"':
                    if i + 1 < n and text[i + 1] == '"':
                        field.append('"')
                        i += 2
                        continue
                    i += 1
                    break
                field.append(text[i])
                i += 1
            if i < n and text[i] not in "\t\n\r":
                raise Failure("mutations.tsv: text after a quoted field")
        while i < n and text[i] not in "\t\n\r":
            if text[i] == '"':
                raise Failure("mutations.tsv: a bare quote in an unquoted field")
            field.append(text[i])
            i += 1
        record.append("".join(field))
        field = []
        if i < n and text[i] == "\t":
            i += 1
            continue
        if text.startswith("\r\n", i):
            i += 2
        elif i < n:
            i += 1
        records.append(record)
        record = []
    return records


def read_table(path):
    if not os.path.exists(path):
        return [], ""
    with open(path, encoding="utf-8", newline="") as f:
        text = f.read()
    records = go_tsv_parse(text)
    if not records or records[0] != COLUMNS:
        raise Failure(f"{path}: the header is not w4mut's 13 columns")
    rows = records[1:]
    for row in rows:
        if len(row) != len(COLUMNS):
            raise Failure(f"{path}: a row of {len(row)} fields")
    if go_tsv(records) != text:
        raise Failure(f"{path}: the table is not as w4mut writes it, so a rewrite would change rows it does not own")
    return rows, text


def single_file(patch_text):
    pairs = re.findall(r"^--- (\S+)[^\n]*\n\+\+\+ (\S+)", patch_text, re.M)
    files = []
    for old, new in pairs:
        if not old.startswith("a/") or not new.startswith("b/") or old[2:] != new[2:]:
            raise Failure(f"a header that does not name one a/ and b/ path: {old} {new}")
        files.append(old[2:])
    return files


def apply(head_bytes, patch_path):
    with tempfile.TemporaryDirectory(prefix="claim-mutations.") as tmp:
        original, mutant = os.path.join(tmp, "original"), os.path.join(tmp, "mutant")
        with open(original, "wb") as f:
            f.write(head_bytes)
        applied = subprocess.run(
            ["patch", "--batch", "--forward", "--fuzz=0", "--no-backup-if-mismatch", "--reject-file=-",
             "-o", mutant, original, patch_path], capture_output=True, text=True)
        report = (applied.stdout + applied.stderr).strip()
        if applied.returncode != 0 or "fuzz" in report:
            raise Failure(f"{os.path.basename(patch_path)} does not apply at fuzz 0: {report}")
        with open(mutant, "rb") as f:
            body = f.read()
    offsets = re.findall(r"Hunk #(\d+) succeeded at (\d+) \(offset (-?\d+) lines?\)", report)
    return body, offsets


def first_changed_line(head_bytes, mutant_bytes):
    old = head_bytes.decode().splitlines(keepends=True)
    new = mutant_bytes.decode().splitlines(keepends=True)
    for tag, i1, _, _, _ in difflib.SequenceMatcher(None, old, new, autojunk=False).get_opcodes():
        if tag != "equal":
            return i1 + 1
    raise Failure("the patch changes nothing")


def plant_id(stem):
    return stem if stem.startswith("claim-") else "claim-" + stem


def main():
    here = os.path.dirname(os.path.abspath(__file__))
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("head")
    parser.add_argument("--repo", default="/legion/workspaces/cybermonklabs/legion/infra-8446")
    parser.add_argument("--controls", default="/legion/scratch/tmp/i8446/r4ctl/i8446-controls")
    parser.add_argument("--plants", default=os.path.join(here, "claim-plants"))
    args = parser.parse_args()
    if not re.fullmatch(r"[0-9a-f]{40}", args.head):
        raise Failure(f"{args.head} is not a 40-hex commit")
    if subprocess.run(["git", "-C", args.repo, "cat-file", "-e", args.head + "^{commit}"], capture_output=True).returncode != 0:
        raise Failure(f"{args.head} is no commit of {args.repo}")

    table = os.path.join(args.controls, "data", "mutations.tsv")
    rows, before = read_table(table)
    sources = {}

    def at_head(path):
        if path not in sources:
            sources[path] = git_file(args.repo, args.head, path)
        return sources[path]

    made, skipped = [], []
    for name in sorted(os.listdir(args.plants)):
        if not name.endswith(".patch"):
            continue
        patch_path = os.path.join(args.plants, name)
        with open(patch_path, encoding="utf-8") as f:
            files = single_file(f.read())
        if len(files) != 1:
            skipped.append((name, files))
            continue
        ident = plant_id(name[: -len(".patch")])
        meta = PLANTS.get(ident)
        if meta is None:
            raise Failure(f"{name}: no test, failure text or change is recorded for {ident}")
        path = files[0]
        test_source = at_head(meta["test_file"]).decode()
        if f"func {meta['test']}(t *testing.T)" not in test_source:
            raise Failure(f"{ident}: {meta['test']} is not in {meta['test_file']} at {args.head}")
        for anchor_path, fragment in meta["anchors"]:
            if fragment not in at_head(anchor_path).decode():
                raise Failure(f"{ident}: {anchor_path} at {args.head} no longer holds {fragment}")
        original = at_head(path)
        mutant, offsets = apply(original, patch_path)
        made.append((ident, path, mutant, offsets, [
            ident, "claim-plant", args.head, path, str(first_changed_line(original, mutant)), sha256(original),
            sha256(mutant), meta["test"], meta["failure"], meta["test_file"], sha256(at_head(meta["test_file"])), "",
            meta["change"]]))

    for ident, path, mutant, offsets, row in made:
        directory = os.path.join(args.controls, "mutations", ident)
        os.makedirs(directory, exist_ok=True)
        with open(os.path.join(directory, os.path.basename(path)), "wb") as f:
            f.write(mutant)
        at = next((i for i, old in enumerate(rows) if old[0] == ident), None)
        if at is None:
            rows.append(row)
        else:
            rows[at] = row
        moved = ", ".join(f"hunk {h} at {line} (offset {off})" for h, line, off in offsets) or "no offset"
        print(f"{ident}\t{path}:{row[4]}\t{moved}")
    for name, files in skipped:
        print(f"skipped {name}: {len(files)} files ({', '.join(files)}), a control-manifest arm")

    os.makedirs(os.path.dirname(table), exist_ok=True)
    written = go_tsv([COLUMNS] + rows)
    staged = table + ".claim-mutations"
    with open(staged, "w", encoding="utf-8", newline="") as f:
        f.write(written)
    os.replace(staged, table)
    print(f"{table}: {len(made)} claim-plant rows, {len(rows)} rows in all")
    if before and written == before:
        print("the table is unchanged")


if __name__ == "__main__":
    try:
        main()
    except Failure as failure:
        print(f"claim-mutations: {failure}", file=sys.stderr)
        sys.exit(1)
