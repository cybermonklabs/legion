/**
 * Every kind of write the page makes (`defineWriteKind`), loaded with the app's shell rather than
 * with the page that makes it, so a reload's kept writes find their kind when the store takes them
 * up (`Writes.resume`) whichever page the reader reloads on: a composer's send, a broadcast, a
 * pick of an issue's priority, assignee or repository, a pin, a table epic creation, a priority's
 * title or description and a new priority, the place a board move gave up as its question
 * closed and a board drop's chosen status change, which gives that place up once a reload took it
 * up, and every plain write (`write-store.ts`).
 */
import "../agents/broadcast-queue";
import "../conversation/held-sends";
import "../issue/issue-field-writes";
import "../issue/pin-write";
import "../priorities/priority-writes";
import "../project/board-place";
import "../project/issues-table-recovery";
import "../threads/thread-message-write";
