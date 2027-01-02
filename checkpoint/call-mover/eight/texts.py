"""texts.py [<piece>=<commit>... tool=<commit>]: writes the message file and the text of each piece; the numbers come from the piece and from the logs of its runs."""
import glob, json, os, re, sys
here = os.path.dirname(os.path.abspath(__file__)); temp = os.environ["TMPDIR"].rstrip("/") + "/"; made = dict(arg.split("=") for arg in sys.argv[1:])
names = json.load(open(here + "/pieces.json"))
TRAILERS = "Legion-Role: implementer\nOmp-Session: 01a2c9fc-027d-76cc-9762-0da78b3dc3b4\n"
WORDS = "no one two three four five six seven eight nine".split()
number = lambda n: WORDS[n] if n < 10 else f"{n:,}"
listed = lambda items: items[0] if len(items) == 1 else ", ".join(items[:-1]) + " and " + items[-1]
title = lambda n: f"test(dispatch): {names[n]['title']} (INFRA-10465)"
def log(name, tree):
    """The run's own lines, where it has ended and ran this tree."""
    path = f"{temp}remote/{name}.log"
    if not os.path.exists(path): return None
    text = open(path, errors="replace").read(); at = text.find("the test command runs"); text = text[at:] if at >= 0 else ""
    return text if re.search(r"^END, fail=", text, re.M) and tree in text else None
def green(n, piece):
    text = log(f"mover30-{n}", piece["tree"])
    if not text: return None, "@RUN@"
    assert "END, fail=0" in text, f"mover30-{n} is red"
    same = re.search(r"^moved: (\d+) of (\d+)", text, re.M); assert same[1] == same[2] == str(piece["moved"])
    rows = re.findall(r"^(tests/\w+): exit \d+, ended (\d+) of \2 tests, passed (\d+), failed (\d+), skipped (\d+)", text, re.M)
    assert [r[0] for r in rows] == [f for f in piece["folders"] if f.startswith("tests/")], rows
    total, skipped = sum(int(r[1]) for r in rows), sum(int(r[4]) for r in rows); failed = re.findall(r"^failed: (\w+);", text, re.M)
    words = f"{total - skipped - len(failed):,} tests pass" + (f", {number(skipped)} {'is' if skipped == 1 else 'are'} skipped" if skipped else "") + "."
    if failed: words += f" {number(len(failed)).capitalize()} {'fails' if len(failed) == 1 else 'fail'} on the commit before too, on the machine of this run: {listed([f'`{f}`' for f in failed])}."
    return f"It ended without a difference. The tool moved {same[1]} of {same[2]} requests.", words
def compared(n, piece):
    mine = [line.split()[0] for line in open(here + "/runs.txt") if line.split()[1] == n]; texts = [log(f"mover30-c{run}", piece["tree"]) for run in mine]
    shown = sum(text.count("the comparison is red, as it has to be") for text in texts if text) == 3
    control = "In all three cases it failed." if shown else ""
    if not all(texts): return None, ""
    if os.path.exists(f"{here}/compared-{n}.txt"): return open(f"{here}/compared-{n}.txt").read().strip(), control
    assert all("END, fail=0" in text for text in texts), f"a comparison of piece {n} is red"
    text = "\n".join(texts); tests = sum(int(x) for x in re.findall(r"^after/tests/\w+: exit \d+, ended (\d+) of", text, re.M))
    other = sorted(set(re.findall(r"^differs between two runs before the move too, and the move does not reach it: (\w+)$", text, re.M)))
    words = f"In {tests:,} tests, each test that this change reaches sent the same requests."
    if other: words += f" {number(len(other)).capitalize()} {'test' if len(other) == 1 else 'tests'} that it does not reach sent other requests. So {'it does' if len(other) == 1 else 'they do'} in two runs of the commit before."
    return words, control
for n in names:
    piece = json.load(open(f"{here}/piece-{n}.json")); head, tool = made.get(n, "@HEAD@"), made.get("tool", "@TOOL@")
    libraries = [f for f in piece["folders"] if not f.startswith("tests/")]; tests = [f for f in piece["folders"] if f.startswith("tests/")]
    what = f"{piece['moved']} requests in {piece['moved_files']} files: the tests of {listed([f'`{f}`' for f in tests])}" + (f", and the shared fixtures in {listed([f'`{f}`' for f in libraries])}" if libraries else "")
    body = f"The tests{' and the fixtures of apitest' if libraries else ''} comment, reply and message through helpers of apitest in place of a request with the address written out."
    if n == "1": body += "\nCreateDocumentComment, SeedUnreadIssueThread, ReplyToMessage and FollowUpMessage are new."
    open(f"{here}/message-{n}.txt", "w").write(f"{title(n)}\n\n{body}\n\n{TRAILERS}")
    same, passed = green(n, piece); result, control = compared(n, piece)
    change = [f"The tool `tools/routecalls` moved {what}. They now call helpers of `apitest`. Folders are paths under `packages/envoy/internal/dispatch/api`.",
        "Each of these requests only sets something up for its test. A request stays as it was where the test checks the route itself, or needs more of the answer than the helper returns."]
    if n == "1": change.append("Four helpers are new and written by hand, because no helper sent their request by the id of its issue, document or message: `CreateDocumentComment`, `SeedUnreadIssueThread`, `ReplyToMessage` and `FollowUpMessage`. `ReplyAs` and `ReplyTo` now call the last two.")
    change.append(f"The tool stays off `main`, on the branch `scratch/infra-10465-routecalls` at commit {tool}. Its input there, `packages/envoy/routecalls.json`, lists the routes and the helpers.")
    change.append(("" if n == "1" else f"`{title('1')}` has to be merged first, because it brings helpers that this pull request calls. ") + "No changelog entry: only tests change.")
    unproven = ["The comparison ignores values that differ in each run, such as ids, times and signed tokens. So it does not see a comment that goes to another thread. The tests themselves check that.",
        "It sees the body of a request only as far as the server read it. Where a test uses a real connection, it sees the status of a refusal and not its code.",
        "Some tests send other requests in each run, before this change too. So for a whole folder the command can end with 1 and name such tests. Which tests the change reaches was found by following the names of the changed functions through their callers."]
    if n == "1": unproven.append("Tests of other folders call `ReplyAs` and `ReplyTo` too. Here they ran only where this text names their folder.")
    if libraries: unproven.append("Tests of other folders call the shared fixtures too. `ci` runs them. The comparison covers only a few of them, chosen so that each changed fixture is called.")
    comparison = f"""The command runs the tests of these folders on both commits. It compares each request that reaches a route of the server by method, address, headers and body. It also compares the status and the code of each refusal. A test that waits by repeating a GET may repeat it another number of times. It needs the tests' PostgreSQL server in `DISPATCH_TEST_DATABASE_URL`. One folder is enough for a first look, for example `{names[n]['one']}`.{" " + result if result else ""}

  ```
  tools/routecalls/same-requests.sh {head}~1 {head} {' '.join(tests)}
  ```
"""
    if not result: unproven.insert(0, "That no request changed. The comparison runs beside `ci`, and its result was not there yet when this text was written. " + comparison.rstrip())
    open(f"{temp}briefs/call-mover-{n}-body.md", "w").write(f"""# {title(n)}

**Outcome:** The pull request that deletes the old comment and message routes no longer has to change these {piece['moved']} requests one by one, because their addresses now stand in shared test helpers.

**Why:** INFRA-10465 gives comments and messages one address each under `/api/v2` and deletes the old routes. These tests wrote an old address only to set something up, so each of them would have had to change with the route.

**Change:**
{chr(10).join('- ' + c for c in change)}

**Proven by:** both commands run in a checkout of the tool's commit.
- The tool alone gives these folders. The command puts them back to the commit before, lets the tool write them, and compares them with this pull request. It fails if there is a difference. {same or '@RUN@'}

  ```
  tools/routecalls/same-files.sh {head}~1 {head} {' '.join(piece['folders'])}
  ```
- The tests of these folders still pass: {passed}
{"- No request changed. " + comparison if result else ""}""" + (f"""- The comparison notices a change. It has to fail for tests that call `CreateThreadComment` when that helper adds a space to the comment's text, and when it sends the comment twice. It also has to fail when the server gives one refusal another code. {control}
""" if control else "") + f"""
**Not proven:**
{chr(10).join('- ' + u for u in unproven)}

Checks: `dispatch results --issue INFRA-10465`, head {head}
""")
    print(n, head, "waits for a run" if "@RUN@" in (same or "@RUN@") + passed else "complete", "" if result else "(comparison not there yet)")
open(here + "/message-tool.txt", "w").write(f"test(dispatch): routecalls leaves no file out and compares refusals (INFRA-10465)\n\nThe input names no file any more that waits for another pull request.\nThe recorder writes down each refusal with its status and code, and the comparison shows a changed one.\nThe comparison hides both halves of a token in two parts.\n\n{TRAILERS}")
