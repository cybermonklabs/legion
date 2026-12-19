---
title: "A browser test of an editor node view scrolls the drop target first, clicks far below the fold with nothing focused in Firefox, and proves in-app navigation with a page marker"
category: testing
tags:
  - playwright
  - drag-and-drop
  - firefox
  - prosemirror
  - e2e
  - dispatch-web
date: 2026-10-12
status: active
module: packages/dispatch/e2e
related_issues:
  - "LEGION-695"
  - "sjawhar/legion#1928"
  - "INFRA-7107"
---

# A browser test of an editor node view scrolls the drop target first, clicks far below the fold with nothing focused in Firefox, and proves in-app navigation with a page marker

- **Before `locator.dragTo(target)`, scroll the target into view and assert the source is still in
  the viewport.** Playwright auto-scrolls the target at the move, after the press, and desktop
  Chromium takes the drag's source from whatever stands at the press point on the screen when the
  drag begins (Blink's `MouseEventManager::HandleDrag` hit-tests the press point again). With
  nothing draggable there it begins no drag (observed: mousedown on the source, mousemove on the
  target, mouseup, click — no `dragstart`, document unchanged); with another draggable node there
  it drags that node. The failure reads as a product bug ("the node did not move", or the wrong
  node moved), not as a harness one. The phone project's viewport fits both, so the row passes
  there and fails on desktop alone.
- **Scroll the drop target into view only once everything above it has its final height.** A
  picture whose load ends after that scroll changes height (a broken one grows by 25 px), pushes
  the target back out of view, and so brings back the scroll after the press. Wait for the load's
  end (`toHaveJSProperty("complete", true)` on the `<img>`) before the scroll.
- **A click lock for a focusable element inside a node view clicks it on a fresh load, far below
  the fold, with the editor never focused, in Firefox.** The same click passes in Firefox on a
  five-line document and in Chromium on any; the engine difference shows only when ProseMirror's
  focus handler has somewhere else to scroll the caret to (forty filler paragraphs, nothing
  clicked). Add the spec to the `firefox` project's `testMatch` and to the exhaustive list of its
  specs in `packages/dispatch/AGENTS.md`, with the reason.
- **`expect(page).toHaveURL(...)` cannot tell an in-app navigation from a full page load.** When
  the behaviour promised is the SPA's click handler (editor state and scroll kept), set a window
  property with `page.evaluate` before the click and expect it to survive after the URL changed.
- **Read the stored document back, not the DOM, after a drag.** The defect a wrong drag source
  causes is written into the markdown (the browser's link HTML as a link mark) while the DOM looks
  plausible; poll the text route until the order changes, then assert the node's line occurs once
  and the invented words do not.
- **When the suite's rows are on Chromium only, say so in the proof.** The tester's independent
  Firefox run is what found the focus defect; a proof that names one engine lets the next role pick
  the other.

## Evidence (LEGION-695, sjawhar/legion#1928)

`packages/dispatch/e2e/pictures.e2e.ts` Test B drags the picture view's fallback link onto the last
paragraph: without the pre-scroll the chromium row saw no `dragstart` at 1280×720 (the paragraph
sat at y=756), with it the drag went through on both projects; the row polls
`GET /api/v1/issues/<KEY>/artifacts/<slug>/text` for the moved order and asserts one occurrence
and no `[KEY slug](`. The tester's `e2e/picture-link-click.e2e.ts` builds forty paragraphs and
clicks the link on a fresh load; it was red on firefox alone (URL still `/spec`) and green on
chromium and iphone until fcf0ad1b. In-app navigation was proved only by hand, with
`window.__marker = "kept"` surviving the click in both engines (`.legion/LEGION-695/implement.json`
round-3 proof); both specs still assert `toHaveURL` alone, the marker line is the open improvement.

## Evidence (INFRA-7107)

The same row failed 4 times in 120 runs of main `faa4b347` on a native runner. With an event log
added to the page it failed 4 times in 60 there and 0 times in 100 under gVisor; in each failure
the log showed the press landing on the versioned link at y=315. A broken
`https://example.invalid/logo.png` above the drop paragraph failed after the pre-scroll, and pushed
the paragraph from y=695 to y=720. `dragTo` then scrolled
136 px after the press, and `dragstart` fired on the unversioned picture, 135 px below, so that
picture moved. With the wait for the logo's `complete` before the pre-scroll, 180 runs on the same
runner passed. The planted fault
`packages/dispatch/e2e/planted-faults/pictures/logo_fails_after_the_drag_scroll.patch` holds the
logo's failure until after the scroll and waits for the logo's load to end only after that scroll,
and the row then fails every time.
