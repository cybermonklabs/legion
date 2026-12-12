# Dispatch design system

How a page of Dispatch is built from the shared components in this folder. Read it before you
style a page.

The aim: calm, tight and consistent. Controls in one row are the same size, cards have the same
radius, and every block of a page starts at the same left edge. If you are about to write a
height, a radius, a border colour or a hover on a `<button>`, an `<input>` or a page head, use
the component instead.

## Which component for what

| You need | Use | From |
| --- | --- | --- |
| A button | `<Button variant size>` | `Button.tsx` |
| A link or `summary` that looks like a button | `buttonClassName({ variant, size })` | `Button.tsx` |
| A view switch (List or Board) | `<SegmentedControl>` | `SegmentedControl.tsx` |
| A button that says why it is refused | `<RefusableButton>` | `RefusableButton.tsx` |
| A text input, select or textarea | `<Input>`, `<Select>`, `<Textarea>` | `Field.tsx` |
| A label above a control, and its error below it | `<Field label error>` | `Field.tsx` |
| The head of a page | `<PageHeader title description actions eyebrow>` | `Layout.tsx` |
| The head of a section | `<SectionHeader title description action>` | `Layout.tsx` |
| A bordered surface | `<Card>` or `cardClassName()` | `Layout.tsx` |
| A search box | `<SearchBox>` | `SearchBox.tsx` |
| A row of search, filters and view controls | `<ControlRow>` | `ControlRow.tsx` |
| A control that opens a panel | `<PanelTrigger>`, `<DisplayMenu>`, `<MultiSelect>` | their files |
| A plain table | `<TableShell>` with `TableHead`, `TableRow`, `TableCell` | `TableShell.tsx` |
| A sortable, filterable table | `<DataTable>`, `<Pager>`, `<SelectionBar>` | their files |
| A pill the reader presses (filter, toggle, remove) | `<Chip>` | `Chip.tsx` |
| A label, a status or an approval state | `<Pill>`, `<LabelPill>`, `<StatusPill>` | `Pill.tsx` |
| Tabs | `<Tabs>` | `Tabs.tsx` |
| Nothing to show | `<EmptyState>` | `EmptyState.tsx` |
| Copy a value, pin a thing, fold rows | `<CopyButton>`, `<PinButton>`, `<DisclosureToggle>` | their files |
| A page of more rows | `<ShowMore>` | `ShowMore.tsx` |

`one-definition.test.ts` refuses a page that writes its own search box, table or panel.

## Sizes

Every control takes its size from the page as a `ControlSize` (`control-names.ts`):
`comfortable`, `compact` or `toolbar`. `controlPadding` gives each size its height and its 44 px
touch target, so `Button`, `Input` and `Select` at one size line up with a `SearchBox` or a
`Chip` at the same size. Do not mix sizes in one row.

- `comfortable` (the default): 44 px.
- `compact`: 44 px where a finger is the pointer, 32 px from `md`.
- `toolbar`: 44 px below 1280 px, and 34 px from 1280 px up, the height of a table toolbar.

`Button`, `Input`, `Select` and `Textarea` draw `text-sm` at every size, as `SearchBox` does. The
type scale is the base guide's: 22 px, 15 px, `text-sm` and `text-xs`.

## Buttons

```tsx
<Button variant="primary" type="submit">Save</Button>
<Button>Cancel</Button>                               {/* secondary is the default */}
<Button variant="ghost" size="compact">Clear filters</Button>
<Button variant="danger">Revoke</Button>
<Button variant="ghost" iconOnly aria-label="Close"><CloseIcon /></Button>
<Button variant="primary" loading>Saving…</Button>
<Button aria-pressed={on} onClick={toggle}>Wrap</Button>    {/* a toggle: the pressed fill */}
<Link className={buttonClassName({ variant: "primary" })} to="/">Back to inbox</Link>
```

- `primary`: the filled accent, **at most one per view**: the thing the page is for.
- `secondary` (the default): the surface inside a 1 px rule. Every other action that stands
  alone.
- `ghost`: no rule and no fill at rest. Actions inside a row, a toolbar or a card head, and
  every icon-only button.
- `danger`: destroys or revokes. The secondary shape with the danger text.
- `iconOnly` makes the button square and needs an `aria-label`.
- `className` is for placement only: a margin, `w-full`, a grid cell. Never a colour, a height,
  a radius, a padding or a font.
- `disabled` and `aria-disabled` both draw the look of a button that cannot be pressed.
  `loading` holds the button as `heldPress` does (`held-press.ts`): `aria-disabled` and
  `aria-busy`, never `disabled`, so it keeps the focus and its Tab stop, and a press or a form's
  submission through it does nothing. It draws a spinner.
- A toggle (`aria-pressed`) is `secondary` or `ghost`: the pressed fill is drawn for their text,
  and `primary` takes none. A set of toggles of which one is chosen is a `SegmentedControl`.
- A button with text reads as a verb: "Save", "New project". No trailing punctuation.

## Fields

```tsx
const id = useId();
<Field label="Name" htmlFor={`${id}-name`} error={refusal} errorId={`${id}-name-error`}>
  <Input
    id={`${id}-name`}
    aria-invalid={refusal !== undefined}
    aria-describedby={refusal === undefined ? undefined : `${id}-name-error`}
    value={name}
    onChange={…}
  />
</Field>
<Field label="Default assignee" htmlFor={`${id}-assignee`}>
  <Select id={`${id}-assignee`} value={v} onChange={…}>…</Select>
</Field>
<Field label="Production jobs" htmlFor={`${id}-jobs`}>
  <Textarea id={`${id}-jobs`} mono rows={3} />
</Field>
```

- `Input` and `Select` take a button's size, so a field and a button in one row line up.
- `surface="recessed"` when the field sits inside a `Card`. The default is a field on the page.
- `mono` is for identifiers: a repository, a path, a job name.
- `Select` is the native select with a chevron of its own. `className` sets the wrapper's width
  (`w-full` by default).
- A control that must read as a field without being one (the trigger of a list that opens a
  panel) takes `fieldLookClassName()`: the field's corners, rule and colours, without its size.
- A label goes **above** its control. Use `Field`, whose `htmlFor` is the control's `id`. For a
  `legend`, or a label that is not a `Field`'s, use `fieldLabelClassName`.
- A field carries no help text: no sentence under it, in its placeholder or in a tooltip that
  explains how the app works (`packages/dispatch/AGENTS.md`). The line under a field is its error
  alone, and the control names it with `aria-describedby` and `aria-invalid`.
- The fields of a form are 16 px apart (`gap-4`). A label, its control and its error are 8 px
  apart, which is `Field`'s own gap.
- A checkbox or a radio keeps the native control: `<label className="flex items-center gap-2
  text-sm">` with the input first.

## Page layout

```tsx
<section className="max-w-5xl">        {/* a reading page; a table page takes the full width */}
  <PageHeader title="Machines" description="Every machine a live session names." actions={…} />
  <div className="space-y-8">           {/* sections 32 px apart */}
    <section aria-labelledby="x-heading">
      <SectionHeader id="x-heading" title="Projects" description="…" action={…} />
      …content…
    </section>
  </div>
</section>
```

- The page title is 22 px semibold (`PageHeader`) and a section heading 15 px semibold
  (`SectionHeader`). Each breaks inside a long word rather than widen the page. Body text is
  `text-sm`, and meta and labels are `text-xs`.
- `PageHeader` has 24 px under it and `SectionHeader` 12 px. Sections are 32 px apart
  (`space-y-8`), blocks inside a section 16 px (`space-y-4`), related rows 8 px (`space-y-2`)
  and items inside a row 8 px (`gap-2`). All spacing is a multiple of 4 px.
- A back link or a breadcrumb is the header's `eyebrow`.
- Every block on the page shares the page's left edge: the title, the description, the toolbar,
  the table's first column and the form's first field.

## Cards and lists

- `Card`: `rounded-lg`, a 1 px rule, the surface fill and 16 px of padding (`padding="sm"` is
  12 px, and `"none"` is for a card whose rows run edge to edge). A card is one object (an agent,
  a broadcast, a machine) or one panel. Do not wrap a whole section in a card, and do not nest
  cards.
- A list of cards is `space-y-2`. Rows inside one card are divided by a rule, each row
  `px-4 py-3`.
- An empty list is one `EmptyState`, in the place the list would be.

## Colours

Every colour is a token of `styles.css` (`@theme`), which carries both schemes. A page takes a
colour through a composite of `theme/classes.ts` or `theme/shell-classes.ts`, or through a token
utility (`bg-surface`, `text-ink-muted`, `border-line`). A Tailwind palette colour (`bg-slate-100`)
outside `theme/` fails `no-raw-colors.test.ts`. A pair of text and fill a page draws is one that
`classes.ts` holds to its contrast. Look at every change in both schemes.

## Focus, hover, disabled

- `styles.css` defines the focus colour, not a ring. `Button` and the fields draw the ring that
  `SegmentedControl` and `SearchBox` draw (`focus-visible:ring-2` in `focusVisibleRing`), apart
  from the field's rule, so an invalid field still shows its focus. Do not write another.
- Disabled is each variant's own look. Do not add `opacity-50` to a `Button`.

## The new issue page is separate

Controls drawn inside `NoTooltips` (the new issue page) keep that page's own approved palette and
sizes. Some shared components branch on `useTooltips()` for it, such as `RefusableButton` and
`SearchBox`. Leave those branches as they are. `Button`, `Field` and `Layout` do not branch: they
draw the app's palette, so the new issue page does not use them.

## Do and don't

| Do | Don't |
| --- | --- |
| `<Button>` | a hand-rolled `<button className="rounded… border… px… py…">` |
| one size for the controls of one row | 44 px buttons beside 36 px inputs |
| one `primary` per view | two filled buttons side by side |
| `text-xs` in the muted tone for meta | 11 px, `text-[10px]`, uppercase labels |
| `space-y-8` between sections | `mt-6` here and `mt-10` there |
| `<Field label>` above the control | a label beside the control, or a placeholder as the label |
| `<EmptyState>` | a bare grey sentence floating in the page |
| sentence-case labels | UPPERCASE section labels |
