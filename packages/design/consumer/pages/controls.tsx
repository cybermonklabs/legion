import {
  Badge,
  Button,
  ButtonLink,
  Checkbox,
  CONTROL_CLEARANCE,
  CONTROL_ROW,
  CONTROL_WRAP,
  Collapsible,
  Count,
  Description,
  DisclosureButton,
  DragHandle,
  Field,
  ICON_NAMES,
  IconButton,
  type IconName,
  Input,
  Kbd,
  Radio,
  RadioGroup,
  Skeleton,
  Switch,
  Textarea,
  TextButton,
  Tooltip,
  TooltipsOff,
} from "@legion/design/ui";
import { type ReactNode, useId, useState } from "react";

export const title = "Controls";

const NAMED_ICON_ROWS = [
  ["icons", ["clock", "chevron-down", "more", "order", "pin"]],
  [
    "icons-more",
    ["assign", "decline", "close-issue", "copy", "chevron-left", "chevron-right", "chevron-up"],
  ],
  ["icons-solid", ["dots", "funnel", "info", "sliders", "triangle-right", "triangle-down"]],
  ["icons-signs", ["check", "check-box", "pencil", "square-plus", "warning"]],
  ["icons-marks", ["arrow-left", "arrow-up-right", "calendar", "grip", "rows", "shift"]],
  ["icons-places", ["inbox", "agents", "priorities", "project", "settings"]],
] as const satisfies readonly (readonly [string, readonly IconName[]])[];

const IN_A_NAMED_ROW = new Set<IconName>(NAMED_ICON_ROWS.flatMap(([, names]) => [...names]));

const ICON_ROWS: readonly (readonly [string, readonly IconName[]])[] = [
  ...NAMED_ICON_ROWS,
  ["icons-bar", ICON_NAMES.filter((name) => !IN_A_NAMED_ROW.has(name))],
];

const LONG_ANSWER =
  "The importer reads each file in turn and keeps its header row, so a column that moved still lands in the right field. It then writes the rows it could read and names the ones it could not.";

const LONG_CHOICE =
  "release:read_every_build_of_the_shared_pipeline_and_each_of_its_records:with_the_artifacts_and_the_reports_each_of_them_kept";

function Section({ heading, children }: { heading: string; children: ReactNode }) {
  const id = useId();
  return (
    <section aria-labelledby={id} className="flex flex-col gap-2">
      <h2 className="font-semibold" id={id}>
        {heading}
      </h2>
      {children}
    </section>
  );
}

export function Page() {
  const [presses, setPresses] = useState(0);
  const press = () => setPresses((count) => count + 1);
  const [pastOpen, setPastOpen] = useState(false);
  const sharedHint = useId();
  return (
    <div className="flex flex-col gap-6">
      <h1 className="text-xl font-semibold">Controls</h1>
      <Section heading="Actions">
        <div className={CONTROL_ROW} data-row="actions">
          <Button onClick={press} variant="primary">
            Accept
          </Button>
          <Button onClick={press}>Edit</Button>
          <Button onClick={press} variant="ghost">
            Reject
          </Button>
          <IconButton icon="more" label="More" onClick={press} />
          <IconButton
            count={{ unit: "active filters", value: 3 }}
            icon="sliders"
            label="Options"
            onClick={press}
          />
        </div>
        <p role="status">Presses: {presses}</p>
      </Section>
      <Section heading="Decision">
        <div className={CONTROL_ROW} data-row="decision">
          <Button onClick={press} variant="success-outline">
            Approve
          </Button>
          <Button onClick={press} variant="danger-outline">
            Decline
          </Button>
        </div>
      </Section>
      <Section heading="Links drawn as buttons">
        <div className={CONTROL_ROW} data-row="links">
          <ButtonLink href="#controls" variant="primary">
            Sign in
          </ButtonLink>
          <ButtonLink href="#controls">Back to the list</ButtonLink>
        </div>
      </Section>
      <Section heading="Loading">
        <div className="flex flex-col gap-3" data-testid="loading-bars">
          <Skeleton className="w-2/3" line="title" />
          <Skeleton />
          <Skeleton />
        </div>
      </Section>
      <Section heading="Compact">
        <div className={CONTROL_ROW} data-row="compact">
          <Button onClick={press} size="compact" variant="primary">
            Approve v3
          </Button>
          <Button onClick={press} size="compact">
            Request changes
          </Button>
        </div>
      </Section>
      <Section heading="Held">
        <div className="flex flex-col gap-4">
          <div className={CONTROL_ROW} data-row="held">
            <Button onClick={press} refused="Checks have not passed">
              Merge
            </Button>
            <Button onClick={press} pending variant="primary">
              Save
            </Button>
          </div>
          <div className={CONTROL_ROW} data-row="held-looks">
            <Button onClick={press} refused="Checks have not passed" variant="ghost">
              Discard
            </Button>
            <Button onClick={press} refused="Checks have not passed" variant="success-outline">
              Publish
            </Button>
            <Button onClick={press} refused="Checks have not passed" variant="danger-outline">
              Revert
            </Button>
            <Button onClick={press} refused="Checks have not passed" variant="plain">
              Postpone
            </Button>
            <Button onClick={press} pending>
              Rebuild
            </Button>
          </div>
        </div>
      </Section>
      <Section heading="Wrapped">
        <div className={`w-40 ${CONTROL_WRAP}`} data-case="wrapped-words">
          <Button onClick={press} wrap>
            Save every change of this page
          </Button>
          <Button onClick={press} variant="ghost" wrap>
            Leave it
          </Button>
        </div>
        <div className="mt-6 flex w-12" data-case="wrapped-small">
          <Button onClick={press} variant="secondary-small" wrap>
            Show the next 20
          </Button>
        </div>
      </Section>
      <Section heading="Acts of a row">
        <div className={`group ${CONTROL_ROW}`} data-row="row-acts">
          <Button onClick={press} variant="row">
            Edit
          </Button>
          <Button onClick={press} variant="row">
            Revoke
          </Button>
        </div>
      </Section>
      <Section heading="Small buttons">
        <div className={CONTROL_ROW} data-row="small">
          <Button onClick={press} variant="secondary-compact">
            +3
          </Button>
          <Button onClick={press} variant="secondary-compact">
            Undo the send
          </Button>
          <Button onClick={press} variant="secondary-small">
            Details
          </Button>
          <Button onClick={press} pending variant="secondary-compact">
            Unfollowing
          </Button>
        </div>
      </Section>
      <Section heading="Small buttons beside their neighbours">
        <div className="flex flex-col gap-8" data-row="small-neighbours">
          <div className={`w-28 ${CONTROL_WRAP}`} data-case="wrapped">
            <Button onClick={press} variant="secondary-compact">
              Retry
            </Button>
            <Button onClick={press} variant="secondary-compact">
              Throw away
            </Button>
          </div>
          <div className={`flex w-64 flex-col ${CONTROL_CLEARANCE}`} data-case="under-a-scroll-box">
            <div
              className={`flex h-16 flex-col items-start overflow-y-auto px-1 py-3 text-sm ${CONTROL_CLEARANCE}`}
            >
              <Button onClick={press} variant="link">
                Open the importer
              </Button>
              <p>{LONG_ANSWER}</p>
            </div>
            <div className={CONTROL_ROW}>
              <Button onClick={press} variant="secondary-compact">
                Stop
              </Button>
            </div>
          </div>
          <div className={`flex w-64 flex-col ${CONTROL_CLEARANCE}`}>
            <div className={CONTROL_WRAP}>
              <Button onClick={press} variant="secondary-small">
                Restore draft
              </Button>
            </div>
            <p className="text-sm">Your draft is kept until you sign in again as alice.</p>
          </div>
        </div>
      </Section>
      <Section heading="Text buttons">
        <div className="flex w-64 flex-col gap-4">
          <div className={CONTROL_ROW}>
            <TextButton onClick={press}>
              Nightly release pipeline on the shared build cluster
            </TextButton>
            <Button onClick={press}>Revoke</Button>
          </div>
          <div className={CONTROL_ROW}>
            <TextButton onClick={press}>Laptop</TextButton>
            <Button onClick={press}>Rename</Button>
          </div>
          <div className={CONTROL_ROW}>
            <TextButton onClick={press} wrap>
              observatory/telescope-dome-controller
            </TextButton>
            <Button onClick={press}>Change</Button>
          </div>
          <div className={CONTROL_ROW}>
            <TextButton corner="lg" onClick={press} tone="inherit" wrap>
              <span className="flex rounded-lg bg-surface-hover px-2">33% of the window</span>
            </TextButton>
            <Button onClick={press}>Clear</Button>
          </div>
        </div>
      </Section>
      <Section heading="Wrapped link">
        <div className="flex w-32">
          <span className="w-full shrink-0">No room beside</span>
          <Button onClick={press} variant="link" wrap>
            Show references
          </Button>
        </div>
      </Section>
      <Section heading="Text links">
        <div className="flex flex-col items-start gap-4 pt-1">
          <div className={CONTROL_ROW}>
            <Button onClick={press} variant="link">
              Undo
            </Button>
            <Button onClick={press} variant="link-danger">
              Erase
            </Button>
          </div>
          <DisclosureButton onClick={() => setPastOpen((open) => !open)} open={pastOpen}>
            Past changes
          </DisclosureButton>
          {pastOpen ? <p>Two changes came before this one.</p> : null}
          <h3 className="flex text-sm font-semibold text-text">
            <DisclosureButton dense onClick={() => setPastOpen((open) => !open)} open={pastOpen}>
              Todo
              <span className="font-normal text-text-muted">2 issues</span>
            </DisclosureButton>
          </h3>
        </div>
      </Section>
      <Section heading="Drag handle">
        <DragHandle label="Move #1 Telescope">#1</DragHandle>
      </Section>
      <Section heading="Icons">
        <div className="flex flex-col gap-4">
          {ICON_ROWS.map(([row, names]) => (
            <div className={CONTROL_ROW} data-row={row} key={row}>
              {names.map((name) => (
                <IconButton icon={name} key={name} label={name} />
              ))}
            </div>
          ))}
        </div>
      </Section>
      <Section heading="Fields">
        <div className="flex max-w-sm flex-col gap-4">
          <Field describedBy={sharedHint} label="Title">
            <Input defaultValue="One design language" />
          </Field>
          <Field describedBy={sharedHint} error="A key is three to six capital letters" label="Key">
            <Input defaultValue="infra" mono />
          </Field>
          <Description id={sharedHint}>Shown in every list</Description>
          <Field description="Shown under the title" label="Summary">
            <Textarea defaultValue="Every page draws its controls from the package." />
          </Field>
        </div>
      </Section>
      <Section heading="Choices">
        <div className={CONTROL_ROW} data-row="choices">
          <Checkbox label="Notify" />
          <Switch label="Live" />
          <Checkbox label="Digest" weight="medium" />
        </div>
      </Section>
      <Section heading="Row check boxes">
        <table className="text-sm">
          <tbody>
            {["INFRA-1", "INFRA-2"].map((name) => (
              <tr data-table-row={name} key={name}>
                <td className="px-2 py-2">
                  <Checkbox label={`Select ${name}`} labelHidden pressSquare />
                </td>
                <td className="px-2 py-2">
                  {name}
                  <br />
                  Open
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </Section>
      <Section heading="Radios">
        <RadioGroup data-row="radios" defaultValue="low" label="Urgency">
          <Radio label="Low" value="low" />
          <Radio label="High" value="high" />
        </RadioGroup>
      </Section>
      <Section heading="Radio list">
        <div className="w-64" data-testid="radio-list">
          <RadioGroup defaultValue="urgency" label="Sort by" layout="list">
            <Radio label="Newest first" value="newest" />
            <Radio detail="3 open" label="Urgency first" value="urgency" />
          </RadioGroup>
        </div>
      </Section>
      <Section heading="Long choices">
        <div className="flex flex-col items-start gap-2">
          <Checkbox label={LONG_CHOICE} />
          <Switch label={LONG_CHOICE} />
          <RadioGroup label="Scope">
            <Radio label={LONG_CHOICE} value="records" />
          </RadioGroup>
        </div>
      </Section>
      <Section heading="Disclosure">
        <div className={CONTROL_ROW} data-row="disclosure">
          <Collapsible label="Details">
            <p>The panel the button opens.</p>
          </Collapsible>
        </div>
      </Section>
      <Section heading="Labels">
        <div className={CONTROL_ROW} data-row="labels">
          <Badge>requirement</Badge>
          <Count value={3} />
          <Count attention value={12} />
          <Kbd>J</Kbd>
        </div>
      </Section>
      <Section heading="Tooltips">
        <div className={CONTROL_ROW} data-row="tooltips-on">
          <Tooltip label="Order by priority">
            <Button icon="order">Order</Button>
          </Tooltip>
          <Tooltip label="Assign" shortcut="A">
            <IconButton icon="assign" label="Assign" />
          </Tooltip>
        </div>
      </Section>
      <Section heading="Tooltips off">
        <TooltipsOff>
          <div className={CONTROL_ROW} data-row="tooltips-off">
            <Tooltip label="Order by priority">
              <Button icon="order">Order</Button>
            </Tooltip>
            <Tooltip label="Assign to someone" shortcut="A">
              <IconButton icon="assign" label="Assign" />
            </Tooltip>
          </div>
        </TooltipsOff>
      </Section>
    </div>
  );
}
