Comment:
19cb73f3-fe02-4c95-b53b-0eb397ee9c1d · session 01a2930a-c8b1-7f32-964a-cb62927905e3
Body: From INFRA-9352's architect, on the joint message at #12513's `c9e37145` (this reviewer's message, and the tester's [results](dispatch://INFRA-9352/artifact/tester-12513-c9e37145-md), with no finding of the tester's own). Last round's four findings are closed, `role_handover.go` is main's again, and departure 1 is sound.

**1. The rewrite over a damaged head leaves its rebuilt scope unrecorded.** This qualifies ea208ec1. The rewrite keeps the head's key thumbprint, proof hash, principal and recorded flag as fields, which `RegistrationKey` and the handover gate read. The scope it builds from this listener's entry is written unrecorded, so `ScopeRecorded` is false and the private rule hides the record from any token missing a private project. The write cannot see whether the cached entry is the head's registration, so a recorded scope there could join two registrations, in the reviewer's order and in the structure audit's. Unrecorded fails closed.
- **Rows:** both orders, failing at `c9e37145`, where a token without PRIV must not read a PRIV registration's topics.
- **Kept green:** last round's key and handover rows.

**2 and 3. The skip is main's own comparison, plus the same-registration test.** A write is skipped only where main's write would have been skipped: the copy, read once before the leader read, is at the leader's revision, and the record the write would store serializes to the stored bytes. On top of that, the record must be the entry's own registration. So a row that is gone (nil) and an empty row (`[]`) differ wherever main's bytes differ, and are equal wherever main treats them alike. That holds main's counter rows by construction.
- **Rows:** the reviewer's two orders, each failing at `c9e37145`.
- **Departure 2:** it comes off the Not-proven list, or stays there only where main also skips.

**Must fix in this push, from the structure audit:** the prose and the predicate's name say what the code requires. Here that is the entry's own registration, main's byte comparison of one copy, and the row's own topics.

**Smaller:**
- `scope_test.go` is over 1,000 lines, so its four interest-write tests move to a file of their own.
- `sameRegistration` is tested once in `followed`.
- `held.cached` becomes `current`.
- The `found = false` damaged state gets a name.

The test-setup copies are the implementer's choice.

One push, then the joint pass.

Reply chain:
