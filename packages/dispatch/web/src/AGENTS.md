## Layout

1. A component that shows several elements in a row names its groups, in a fixed order, in its doc comment. Each element is in one group.
2. When a row is too narrow, a whole group moves to the next line. The entries of a group may wrap inside it. Text that does not fit truncates inside its own element, with the whole text as its title, or wraps inside it. It never pushes the next element out.
3. A list of chips that comes from data shows at most 10 entries while it is closed, then "+N", which shows the rest in place. `components/CappedGroup.tsx` does this and marks the list `data-layout-group`.
4. Nothing scrolls sideways, and nothing is cut off sideways without an ellipsis. A code block, a picture, a data table and a box marked `data-layout-scroll="board"` may scroll inside their own box.
5. A header or a row holds an element only when a reader acts on it there, when it says something is wrong now, or when it says where the item sits in a tree or an order, such as its parent or its priority. Every other property goes into the component's Details, as a label and a value — except one the page already shows at every width outside a closed disclosure, which is removed rather than drawn twice. On the issue page, Details is a sidebar of groups that is always shown (dispatch://INFRA-1196/artifact/design-discovery-md, 11.2 and 11.7). A property that seems to serve no reader is removed only on its page's owner's decision, recorded in Dispatch. A narrow row drops no property: its group moves to the next line, as point 2 says.
6. Nothing appears, hides or moves because of a state the reader cannot see or set. The reader sets the width and opens each disclosure.

`bun run e2e:layout` checks points 2 (cut text), 3 and 4 at 360, 900, 1280, 1440, 1920, 2560 and 3840 px, plus 761, 762, 768, 1024, 1279 and 1664 px on the new issue page.
It reads the space beside rails and panels, the column's 24 px insets and capped blocks from 1280 px, compares exempt box widths at 1440 and 3840 px, and checks open Details for overlap above 761 px.
It compares in-flow blocks at least 480 px wide at 2560 and 3840 px.
It reports a block that grows by less than 1 px and differs from its content width by more than 1 px.
At 3840 px it judges the measured `block` or `flow-root` parent instead when a block in its flow has computed `width: auto` and `max-width: none` and fills its content box within 1 px.
Mark a part that keeps its width by design, such as a chip, a fixed chart track or a control, with `data-keeps-width` and a comment that says why; text is no such part, since every page's text takes the width the window leaves.
On the new issue page it also checks that header and view controls clear one another and open Details, and compares the page's boxes with a Details-closed page of the same width.
A reviewer checks the other points.
