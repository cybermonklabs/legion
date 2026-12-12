`packages/dispatch/ARCHITECTURE.md`, "Modules", holds the modules that the code under this directory goes through; the layout rules of its pages follow here.

## Layout

1. A component that shows several elements in a row names its groups, in a fixed order, in its doc comment.
   Each element is in one group.

2. When a row is too narrow, a whole group moves to the next line.
   The entries of a group may wrap inside it.
   Text that does not fit truncates inside its own element, with the whole text as its title, or wraps inside it.
   It never pushes the next element out.

3. A list of chips that comes from data shows at most 10 entries while it is closed, then "+N", which shows the rest in place.
   `components/CappedGroup.tsx` does this and marks the list `data-layout-group`.

4. Nothing scrolls sideways, and nothing is cut off sideways without an ellipsis.
   A code block, a picture, a data table, a box marked `data-layout-scroll="board"` and an issue map's own box, marked `data-layout-scroll="map"`, may scroll inside their own box.

5. A header or a row holds an element only when a reader acts on it there, when it says something is wrong now, or when it says where the item sits in a tree or an order, such as its parent or its priority.
   Every other property goes into the component's Details, as a label and a value, except one the page already shows at every width outside a closed disclosure, which is removed rather than drawn twice.
   On the issue page these properties stand in the responsive sidebar: after the body through 760 px, folded above it from 761 to 1279 px, and beside it in a sticky, nonshrinking 22rem column from 1280 px.
   The fold's button and `Shift+M` change only vertical layout; the key does nothing outside the middle band.
   Comment threads and Reply drafts remain separate from property groups.
   A property that seems to serve no reader is removed only on its page's owner's decision, recorded in Dispatch.
   A narrow row drops no property: its group moves to the next line, as point 2 says.

6. Nothing appears, hides or moves because of a state the reader cannot see or set.
   The reader sets the width and opens each disclosure.

`bun run e2e:layout` checks cut text, counted groups and sideways scroll at 360, 900, 1280, 1440, 1920, 2560 and 3840 px.
Every new issue-page route also covers 390, 760, 761, 762, 768, 1024, 1279, 1631 and 1664 px.
Rail-inclusive page frame P excludes the retained comment drawer and chooses the shared 0.875rem/1.5rem inset at 48rem (14/24 px at the default font size).
Rail-inclusive body frame B excludes the horizontal property-sidebar allocation and precedes Contents.
Body views read B; shell inset consumers inherit P's inset.
Deduct the icon rail, Contents and each external panel once, never an internal or above-body sidebar again.
Measure the actual boxed header children, view-row root, fold band, sidebar and column, not the `display: contents` header.
The standard Conversation and marked-document cases use classic scrollbars only for unmodified allocation, inset, preservation and retained comment-drawer readings.
Their equal-B work runs in exactly two extra default-context cases, including the Conversation foot.
Every pair uses default hidden scrollbars, asserts its exact viewport and B, and validates both original P/B/font/rail/inset inputs before reference-only shell normalization.
Header, view-row and sidebar checks stay outside the compared body subtree.
All drawn body/Contents descendants remain subject to the 1 px comparison.
Contents takes a rounded quarter of B, clamped to 280–420 px, and stands from 64rem only while the body keeps 600 px after rail, pane and P-derived insets.
The pane, body row, Outline fallback and one-node-at-a-time reading share `page-frame.tsx`'s `useContentsPaneFit`.
The Contents proof reads proportional/clamped width, remaining room, first paint, pane/Outline switching and focus.
The whole-text proof reads the last word's painted Range rectangles inside every clipping ancestor before and after a frame change.
It requires zero `data-node-more` controls.
The width instrument compares in-flow blocks at least 480 px wide at 2560 and 3840 px.
It reports a block that grows by less than 1 px and differs from its valid intrinsic width by more than 1 px.
An intrinsic probe is an inert, hidden, out-of-flow copy in the same inherited typography and container-query context.
Remove effective `max-width`, `max-inline-size`, minimum inline widths and flex shrinking, then read and remove the copy in the same frame.
A still-constrained copy is invalid and cannot excuse a capped box.
At 3840 px the instrument judges the measured `block` or `flow-root` parent instead when a block in its flow has computed `width: auto` and `max-width: none` and fills its content box within 1 px.
Mark a part that keeps its width by design, such as a chip, a fixed chart track or a control, with `data-keeps-width` and a comment that says why.
Text is no such part, since every page's text takes the width the window leaves.
A reviewer checks the other points.
