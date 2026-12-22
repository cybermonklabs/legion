import {
  Button,
  Combobox,
  ComboboxEmpty,
  ComboboxInput,
  ComboboxItem,
  ComboboxList,
  ComboboxPopup,
  ComboboxTrigger,
  Icon,
  Menu,
  MenuPopup,
  MenuRadioGroup,
  MenuRadioItem,
  MenuTrigger,
} from "@legion/design/ui";
import {
  createContext,
  type KeyboardEvent,
  type ReactNode,
  type RefObject,
  useContext,
  useId,
  useRef,
  useState,
} from "react";
import { Link } from "react-router-dom";
import { ControlPopover } from "../../components/ControlRow";
import { CONTROL } from "../../components/control-names";
import type { DisplayMenuProps, DisplayMenuSection } from "../../components/DisplayMenu";
import type { ViewPanelProps } from "../../components/ViewPanel";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { buildAgentLivePath } from "../refs/page-routes";

const Container = createContext<RefObject<HTMLDivElement | null> | undefined>(undefined);
const FIELD_ROW = "h-7! pointer-coarse:h-9!";
const FIELD_BUTTON = `${FIELD_ROW} w-full min-w-0 justify-between! px-2!`;
const PANEL_SCROLL = "max-h-[max(0px,calc(var(--available-height)_-_10px))] overflow-y-auto";

function opensField(event: KeyboardEvent): boolean {
  if (event.key !== "ArrowRight" || inputMethodKey(event)) return false;
  event.preventDefault();
  event.stopPropagation();
  return true;
}

export function renderInboxPanel(props: ViewPanelProps): ReactNode {
  return (
    <ControlPopover {...props} openOnArrow panelClassName="w-[294px]">
      {(close, container) => (
        <Container.Provider value={container}>
          <div className={PANEL_SCROLL}>{props.children(close)}</div>
        </Container.Provider>
      )}
    </ControlPopover>
  );
}

interface InboxFilterPanelProps {
  readonly agent?: { readonly id: string; readonly name: string; readonly remove: () => void };
  readonly children: ReactNode;
  readonly clear?: () => void;
  readonly count: number;
}

export function InboxFilterPanel({
  agent,
  children,
  clear,
  count,
}: InboxFilterPanelProps): ReactNode {
  const fields = useRef<HTMLDivElement>(null);
  function focusFirstField() {
    fields.current?.querySelector("button")?.focus();
  }
  return (
    <>
      <div className="grid gap-1" ref={fields}>
        {children}
      </div>
      {agent === undefined ? null : (
        <fieldset
          aria-label="Agent"
          className="mt-1 flex min-w-0 items-center justify-between gap-2 px-2"
        >
          <Link
            aria-label={`Open live conversation with ${agent.name}`}
            className="min-w-0 truncate text-sm text-primary underline"
            title={agent.name}
            to={buildAgentLivePath({ left: agent.id, right: null })}
          >
            {agent.name}
          </Link>
          <Button
            aria-label={`Remove Asks from ${agent.name} filter`}
            onClick={() => {
              focusFirstField();
              agent.remove();
            }}
            variant="ghost"
          >
            Remove
          </Button>
        </fieldset>
      )}
      {clear === undefined ? null : (
        <div className="mt-1 flex items-center justify-between gap-2 border-t border-border px-2 pt-1">
          <span className="text-xs text-text-muted">
            {count} {count === 1 ? "filter" : "filters"} applied
          </span>
          <Button
            onClick={() => {
              focusFirstField();
              clear();
            }}
            variant="ghost"
          >
            Clear filters
          </Button>
        </div>
      )}
    </>
  );
}

interface InboxFilterFieldProps {
  readonly children?: ReactNode;
  readonly emptyMessage: string;
  readonly error?: string | null;
  readonly label: string;
  readonly onChange: (selected: string[]) => void;
  readonly onOpenChange: (open: boolean) => void;
  readonly open: boolean;
  readonly optionDetail?: (value: string) => string | undefined;
  readonly optionDetailLabel?: (value: string) => string | undefined;
  readonly optionLabel: (value: string) => string;
  readonly options: readonly string[];
  readonly searchLabel: string;
  readonly selected: readonly string[];
  readonly triggerAriaLabel: string;
}

export function InboxFilterField({
  children,
  emptyMessage,
  error,
  label,
  onChange,
  onOpenChange,
  open,
  optionDetail,
  optionDetailLabel,
  optionLabel,
  options,
  searchLabel,
  selected,
  triggerAriaLabel,
}: InboxFilterFieldProps): ReactNode {
  const container = useContext(Container);
  const popupId = useId();
  const errorId = useId();
  const input = useRef<HTMLInputElement>(null);
  const list = useRef<HTMLDivElement>(null);
  const listFirst = useRef(false);
  const selectedText = selected.map(optionLabel).join(", ");
  return (
    <Combobox<string, true>
      autoHighlight
      items={options}
      itemToStringLabel={optionLabel}
      multiple
      onOpenChange={(next) => {
        if (!next) listFirst.current = false;
        onOpenChange(next);
      }}
      onValueChange={onChange}
      open={open}
      value={selected}
    >
      <ComboboxTrigger
        aria-controls={open ? popupId : undefined}
        aria-haspopup="dialog"
        aria-label={triggerAriaLabel}
        className={FIELD_BUTTON}
        onKeyDown={(event) => {
          if (open || !opensField(event)) return;
          listFirst.current = true;
          onOpenChange(true);
        }}
        role="button"
        tabIndex={0}
      >
        <span className="min-w-0 truncate">{children ?? label}</span>
        {children === undefined && selectedText !== "" ? (
          <span className="min-w-0 truncate text-xs text-text-muted" title={selectedText}>
            {selectedText}
          </span>
        ) : null}
        <span className="shrink-0 -rotate-90">
          <Icon name="chevron-down" />
        </span>
      </ComboboxTrigger>
      <ComboboxPopup
        align="start"
        aria-label={`${label} filter choices`}
        className="w-64"
        container={container}
        id={popupId}
        initialFocus={(interaction) =>
          listFirst.current || interaction === "touch" ? list.current : input.current
        }
        onFocus={(event) => {
          // Right-arrow navigation enters the options without turning the search field on.
          if (event.target === list.current) event.preventBaseUIHandler();
        }}
      >
        <ComboboxInput
          aria-describedby={error ? errorId : undefined}
          aria-label={searchLabel}
          className="mb-1 shrink-0"
          placeholder={searchLabel}
          ref={input}
        />
        <ComboboxList aria-label={`${label} options`} ref={list}>
          {(value: string) => {
            const name = optionLabel(value);
            const detail = optionDetail?.(value);
            const spokenDetail = optionDetailLabel?.(value) ?? detail;
            return (
              <ComboboxItem
                aria-label={spokenDetail === undefined ? name : `${name}, ${spokenDetail}`}
                className={FIELD_ROW}
                key={value}
                value={value}
              >
                <span className="min-w-0 flex-1 truncate">{name}</span>
                {detail === undefined ? null : (
                  <span className="shrink-0 text-xs text-text-muted">{detail}</span>
                )}
              </ComboboxItem>
            );
          }}
        </ComboboxList>
        <ComboboxEmpty>{emptyMessage}</ComboboxEmpty>
        {error ? (
          <p className="px-2 py-1 text-xs text-text-muted" id={errorId} role="alert">
            {error}
          </p>
        ) : null}
        {selected.length > 0 ? (
          <Button
            onClick={() => {
              list.current?.focus();
              onChange([]);
            }}
            variant="ghost"
          >
            {`Clear ${label.toLowerCase()}`}
          </Button>
        ) : null}
      </ComboboxPopup>
    </Combobox>
  );
}

function ViewField({
  active,
  label,
  onOpenChange,
  section,
}: {
  readonly active: boolean;
  readonly label: string;
  readonly onOpenChange: (open: boolean) => void;
  readonly section: DisplayMenuSection;
}): ReactNode {
  const container = useContext(Container);
  const selected = useRef<HTMLElement>(null);
  const current = section.options.find((option) => option.value === section.value);
  return (
    <Menu
      modal={false}
      onOpenChange={onOpenChange}
      onOpenChangeComplete={(open) => {
        if (open) selected.current?.focus();
      }}
      open={active}
    >
      <MenuTrigger
        aria-description={current?.label}
        aria-haspopup={false}
        aria-label={label}
        className={FIELD_BUTTON}
        onKeyDown={(event) => {
          if (!active && opensField(event)) onOpenChange(true);
        }}
      >
        <span className="shrink-0">{label}</span>
        <span className="min-w-0 truncate text-xs text-text-muted">{current?.label}</span>
        <span className="shrink-0 -rotate-90">
          <Icon name="chevron-down" />
        </span>
      </MenuTrigger>
      <MenuPopup
        align="start"
        aria-label={label}
        className="w-56"
        container={container}
        role="group"
      >
        <MenuRadioGroup onValueChange={section.onChange} value={section.value}>
          {section.options.map((option) => {
            const checked = option.value === section.value;
            return (
              <MenuRadioItem
                aria-label={option.label}
                className={FIELD_ROW}
                closeOnClick
                key={option.value}
                label={option.label}
                ref={
                  checked
                    ? (element) => {
                        selected.current = element;
                      }
                    : undefined
                }
                render={(
                  { "aria-checked": _checked, children, className, role: _role, ...item },
                  state
                ) => (
                  <label className="relative block">
                    <input
                      {...item}
                      checked={checked}
                      className="peer absolute inset-0 size-full cursor-pointer opacity-0"
                      readOnly
                      type="radio"
                      value={option.value}
                    />
                    <span
                      className={`${className} peer-focus-visible:ring-2 peer-focus-visible:ring-focus ${state.highlighted ? "bg-surface-hover" : ""}`}
                    >
                      {children}
                    </span>
                  </label>
                )}
                value={option.value}
              >
                {option.label}
              </MenuRadioItem>
            );
          })}
        </MenuRadioGroup>
      </MenuPopup>
    </Menu>
  );
}

function InboxViewFields({ sections }: { readonly sections: readonly DisplayMenuSection[] }) {
  const [active, setActive] = useState<string | null>(null);
  return (
    <div className={PANEL_SCROLL}>
      {["List", "Threads"].map((group) => (
        <fieldset aria-label={group} className="grid min-w-0 gap-1 px-1 pb-1" key={group}>
          <span className="px-2 pt-1 text-xs font-semibold text-text-muted">{group}</span>
          {sections
            .filter((section) => (section.id === "order") === (group === "Threads"))
            .map((section) => (
              <ViewField
                active={active === section.id}
                key={section.id}
                label={section.label ?? section.id}
                onOpenChange={(open) => {
                  setActive((current) => {
                    if (open) return section.id;
                    return current === section.id ? null : current;
                  });
                }}
                section={section}
              />
            ))}
        </fieldset>
      ))}
    </div>
  );
}

export function renderInboxView({
  appearance,
  label,
  onOpenChange,
  open,
  role,
  sections,
  size,
}: Omit<DisplayMenuProps, "renderPanel">): ReactNode {
  return (
    <ControlPopover
      align={role === undefined ? "left" : "right"}
      appearance={appearance}
      control={CONTROL.displayMenu}
      label={label}
      onOpenChange={onOpenChange}
      open={open}
      openOnArrow={role === undefined}
      panelClassName="w-64"
      role={role}
      size={size}
    >
      {(_, container) => (
        <Container.Provider value={container}>
          <InboxViewFields sections={sections} />
        </Container.Provider>
      )}
    </ControlPopover>
  );
}
