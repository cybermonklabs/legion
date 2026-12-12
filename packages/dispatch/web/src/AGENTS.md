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
   A code block, a picture, a data table, a display formula, a box marked `data-layout-scroll="board"` and an issue map's own box, marked `data-layout-scroll="map"`, may scroll inside their own box.
   A display formula scrolls in its own box alone, never a box around it.
   An inline formula does not scroll: a piece wider than its column is cut with an ellipsis, with its whole source as the preview's title.

5. A header or a row holds an element only when a reader acts on it there, when it says something is wrong now, or when it says where the item sits in a tree or an order, such as its parent or its priority.
   Every other property goes into the component's Details, as a label and a value
   — except one the page already shows at every width outside a closed disclosure, which is removed rather than drawn twice.
   A property that seems to serve no reader is removed only on its page's owner's decision, recorded in Dispatch.
   A narrow row drops no property: its group moves to the next line, as point 2 says.

6. Nothing appears, hides or moves because of a state the reader cannot see or set.
   The reader sets the width and opens each disclosure.

`bun run e2e:layout` checks points 3 and 4, and the cut text of point 2, at 360, 900, 1280, 1440 and 1920 px.
A reviewer checks the other points.
