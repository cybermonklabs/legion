import * as ts from "typescript";

import {
  attribute,
  type Comp,
  calleeName,
  callsOf,
  componentFunction,
  declOf,
  dependsOn,
  drawnIn,
  lookup,
  modOf,
  moduleRefs,
  type Program,
  readIdentifiers,
  resolveExport,
  resolveLocal,
  spreads,
  tagOf,
  text,
  where,
} from "./program";
import { type Item, type TreeKind, type Walked, walkUp } from "./walk";

interface FieldBase {
  readonly homes: ReadonlySet<string>;
  readonly upTo?: ReadonlySet<string>;
}

type DraftField =
  | (FieldBase & {
      readonly component: string;
      readonly sendName?: string;
    })
  | (FieldBase & {
      readonly handle: string;
      readonly hook: string;
      readonly formProp?: string;
    });

const ASK_BODY = "features/ask-body/AskBody.tsx#AskBody";

const ASK_CARD = "features/inbox/AskCard.tsx#AskCard";

const APPROVAL_EXCHANGE = "features/inbox/ReadingPane.tsx#ApprovalExchange";

const DRAFT_FIELDS: readonly DraftField[] = [
  {
    component: "features/conversation/MentionComposer.tsx#MentionComposer",
    homes: new Set(["useComposerSend", "mountDraft", "useKeptDrafts", "useDraftHomes"]),
    sendName: "mutationKey",
  },
  {
    component: "features/inbox/AskThread.tsx#AskReplyComposer",
    homes: new Set(["useReplyDraft"]),
    upTo: new Set([ASK_CARD, APPROVAL_EXCHANGE]),
  },
  {
    formProp: "form",
    handle: "askAnswer",
    homes: new Set(["useAnswerDraft"]),
    hook: "features/inbox/useAskAnswerForm.ts#useAskAnswerForm",
    upTo: new Set([ASK_BODY]),
  },
];

export interface Mount {
  readonly element: ts.Node;
  readonly host: Comp;
  readonly shown: string;
  readonly name: string;
  readonly address: readonly Item[];
  readonly upTo: ReadonlySet<string> | undefined;
  readonly walked: Walked;
}

export interface Edge {
  readonly child: Comp;
  readonly parent: Comp | undefined;
  readonly element: ts.Node;
  readonly lines: Item[];
  readonly hosts: Set<string>;
  readonly walked: Walked | undefined;
  routed: boolean;
}

export interface TreeItem {
  readonly kind: TreeKind;
  readonly host: string;
  readonly mount: string;
  readonly expression: string;
  readonly at: string;
  readonly mounts: readonly string[];
}

export interface Trees {
  readonly program: Program;
  readonly mounts: readonly Mount[];
  readonly edges: readonly Edge[];
  readonly items: readonly TreeItem[];
  readonly unread: readonly string[];
}

function readAddressProps(
  unit: Pick<Comp, "cls" | "fn" | "mod">,
  homes: ReadonlySet<string>
): Set<string> {
  const props = new Set<string>();
  const walk = (node: ts.Node, seen: Set<ts.Node>) => {
    for (const ident of readIdentifiers(node, true)) {
      const found = lookup(ident, unit);
      if (found.kind === "prop") props.add(found.prop);
      if (found.kind !== "local" || seen.has(found.decl)) continue;
      seen.add(found.decl);
      const init = found.decl.initializer;
      if (init === undefined || ts.isArrowFunction(init) || ts.isFunctionExpression(init)) {
        continue;
      }
      const hook = calleeName(init);
      if (hook !== undefined && /^use[A-Z]/.test(hook)) continue;
      walk(init, seen);
    }
  };
  const visit = (node: ts.Node) => {
    if (
      ts.isCallExpression(node) &&
      ts.isIdentifier(node.expression) &&
      homes.has(node.expression.text)
    ) {
      for (const argument of node.arguments) walk(argument, new Set());
    }
    ts.forEachChild(node, visit);
  };
  if (unit.fn.body !== undefined) visit(unit.fn.body);
  return props;
}

function propsRead(item: Item): Set<string> {
  if (item.inside) return new Set();
  return new Set(item.deps.filter((dep) => dep.kind === "prop").map((dep) => dep.name));
}

function addLine(lines: Item[], line: Item): void {
  const same = (other: Item) =>
    other.kind === line.kind && other.at === line.at && other.expression === line.expression;
  if (!lines.some(same)) lines.push(line);
}

function isTreeKind(kind: Item["kind"]): kind is TreeKind {
  return kind !== "slot" && kind !== "helper" && kind !== "element";
}

interface Placed extends Omit<Mount, "name" | "shown"> {
  readonly naming: string | undefined;
}

function mountNames(mounts: readonly Placed[]): Mount[] {
  const taken = new Map<string, number>();
  return mounts.map(({ naming, ...mount }) => {
    const { element, host } = mount;
    const send = naming === undefined ? undefined : attribute(element, naming);
    const base = `<${text(tagOf(element) as ts.Node)}${send === undefined ? "" : ` ${text(send)}`}>`;
    const count = (taken.get(`${host.name} ${base}`) ?? 0) + 1;
    taken.set(`${host.name} ${base}`, count);
    const shown = count === 1 ? base : `${base} #${count}`;
    return { ...mount, name: `${host.name} ${shown}`, shown };
  });
}

function passedLines(element: ts.Node, host: Comp, props: readonly string[]): Item[] {
  const lines: Item[] = [];
  for (const prop of props) {
    const passed = attribute(element, prop);
    if (passed?.initializer === undefined) continue;
    const deps = dependsOn(passed.initializer, host);
    if (deps.length === 0) continue;
    lines.push({
      at: where(passed),
      deps,
      expression: text(passed),
      inside: false,
      kind: prop === "key" ? "key" : "address prop",
      unit: host,
    });
  }
  for (const spread of spreads(element)) {
    lines.push({
      at: where(spread),
      deps: dependsOn(spread.expression, host),
      expression: text(spread),
      inside: false,
      kind: "address prop",
      unit: host,
    });
  }
  return lines;
}

function handedLines(host: Comp, hook: string, props: ReadonlySet<string>): Item[] {
  const line = (node: ts.Node, shown: string): Item => ({
    at: where(node),
    deps: dependsOn(node, host),
    expression: `${hook}(${shown})`,
    inside: false,
    kind: "address prop",
    unit: host,
  });
  const lines: Item[] = [];
  for (const call of callsOf(hook, host)) {
    const argument = call.arguments[0];
    if (argument === undefined) continue;
    if (!ts.isObjectLiteralExpression(argument)) {
      lines.push(line(argument, text(argument)));
      continue;
    }
    for (const property of argument.properties) {
      const name = ts.isSpreadAssignment(property) ? undefined : property.name?.getText();
      if (name === undefined || props.has(name)) {
        lines.push(line(property, `{ ${text(property)} }`));
      }
    }
  }
  return lines;
}

function formLines(
  program: Program,
  host: Comp,
  hook: string,
  props: ReadonlySet<string>,
  formProp: string | undefined
): Item[] {
  const own = handedLines(host, hook, props);
  if (own.length > 0 || formProp === undefined) return own;
  const callers = new Map<string, Comp>();
  for (const { element } of program.usesById.get(host.id) ?? []) {
    if (attribute(element, formProp) === undefined) continue;
    for (const caller of drawnIn(program, element)) callers.set(caller.id, caller);
  }
  return [...callers.values()].flatMap((caller) => handedLines(caller, hook, props));
}

function atTopLevel(node: ts.Node): boolean {
  for (let current = node.parent; !ts.isSourceFile(current); current = current.parent) {
    if (ts.isFunctionLike(current) || ts.isClassLike(current)) return false;
  }
  return true;
}

function handled(program: Program, handle: string): ts.Node[] {
  const found: ts.Node[] = [];
  for (const mod of program.mods.values()) {
    const visit = (node: ts.Node) => {
      if (
        (ts.isJsxSelfClosingElement(node) || ts.isJsxElement(node)) &&
        attribute(node, handle) !== undefined
      ) {
        found.push(node);
      }
      ts.forEachChild(node, visit);
    };
    visit(mod.sf);
  }
  return found;
}

const ROUTES_ID = "route-data.ts#ROUTES";
const ROUTE_COMPONENTS_ID = "route-table.tsx#ROUTE_COMPONENTS";
const APP = "app.tsx";

function routeEntry(
  entry: ts.ObjectLiteralExpression
): { id: string; module: string; component: string; paths: string[] } | undefined {
  const value = (name: string) =>
    entry.properties.find(
      (property): property is ts.PropertyAssignment =>
        ts.isPropertyAssignment(property) && property.name.getText() === name
    )?.initializer;
  const literal = (name: string) => {
    const init = value(name);
    return init !== undefined && ts.isStringLiteralLike(init) ? init.text : undefined;
  };
  const list = value("paths");
  const elements: readonly ts.Expression[] =
    list !== undefined && ts.isArrayLiteralExpression(list) ? list.elements : [];
  const paths = elements.filter(ts.isStringLiteralLike).map((path) => path.text);
  const id = literal("id");
  const module = literal("module");
  const component = literal("component");
  if (id === undefined || module === undefined || component === undefined) return undefined;
  if (paths.length === 0 || paths.length !== elements.length) return undefined;
  return { component, id, module, paths };
}

function readRoutePaths(program: Program, unread: Set<string>): Map<string, string[]> {
  const paths = new Map<string, string[]>();
  const decl = declOf(program, ROUTES_ID);
  let list = decl !== undefined && ts.isVariableDeclaration(decl) ? decl.initializer : undefined;
  while (
    list !== undefined &&
    (ts.isSatisfiesExpression(list) ||
      ts.isAsExpression(list) ||
      ts.isParenthesizedExpression(list))
  ) {
    list = list.expression;
  }
  if (list === undefined || !ts.isArrayLiteralExpression(list) || list.elements.length === 0) {
    unread.add(`${ROUTES_ID}: no list of entries the census reads, so it places no page`);
    return paths;
  }
  for (const entry of list.elements) {
    const read = ts.isObjectLiteralExpression(entry) ? routeEntry(entry) : undefined;
    if (read === undefined) {
      unread.add(
        `${where(entry)}: an entry of ROUTES whose id, paths, module and component are not all literals the census reads`
      );
      continue;
    }
    const mod = program.mods.get(read.module);
    const id = mod === undefined ? undefined : resolveExport(program, mod, read.component);
    if (id === undefined || !program.comps.has(id)) {
      unread.add(
        `${where(entry)}: the entry "${read.id}" of ROUTES draws ${read.component} of ${read.module}, which is no component the census reads`
      );
      continue;
    }
    paths.set(id, [...(paths.get(id) ?? []), ...read.paths]);
  }
  return paths;
}

interface RouteDrawing {
  readonly route: ts.Node;
  readonly page: ts.Node;
  readonly parents: readonly Comp[];
}

function readRouteDrawing(program: Program, unread: Set<string>): RouteDrawing | undefined {
  const app = program.mods.get(APP);
  if (app === undefined) {
    unread.add(`${APP}: no module the census reads, so it places no page of ROUTES`);
    return undefined;
  }
  const scope = { mod: app };
  const resolves = (node: ts.Node, id: string) =>
    ts.isIdentifier(node) &&
    lookup(node, scope).kind === "module" &&
    resolveLocal(program, app, node.text) === id;
  const paramOf = (node: ts.Node | undefined) => {
    if (node === undefined || !ts.isIdentifier(node)) return undefined;
    const found = lookup(node, scope);
    return found.kind === "param" ? found.fn.parameters[found.index] : undefined;
  };
  const mapAround = (node: ts.Node, isList: (list: ts.Expression) => boolean) => {
    for (let current = node.parent; !ts.isSourceFile(current); current = current.parent) {
      const call = current.parent;
      if (
        (ts.isArrowFunction(current) || ts.isFunctionExpression(current)) &&
        ts.isCallExpression(call) &&
        call.arguments[0] === current &&
        ts.isPropertyAccessExpression(call.expression) &&
        /^(map|flatMap)$/.test(call.expression.name.text) &&
        isList(call.expression.expression)
      ) {
        return current;
      }
    }
    return undefined;
  };
  const passedExpression = (passed: ts.JsxAttribute | undefined) =>
    passed?.initializer !== undefined && ts.isJsxExpression(passed.initializer)
      ? passed.initializer.expression
      : undefined;
  const read: RouteDrawing[] = [];
  let inMap = 0;
  const visit = (node: ts.Node) => {
    ts.forEachChild(node, visit);
    if (!ts.isJsxSelfClosingElement(node) && !ts.isJsxElement(node)) return;
    if (text(tagOf(node) as ts.Node) !== "Route") return;
    const perEntry = mapAround(node, (list) => resolves(list, ROUTES_ID));
    if (perEntry === undefined) return;
    inMap += 1;
    const entry = perEntry.parameters[0];
    const field = (of: ts.Node | undefined, name: string) =>
      entry !== undefined &&
      of !== undefined &&
      ts.isPropertyAccessExpression(of) &&
      of.name.text === name &&
      paramOf(of.expression) === entry;
    const path = mapAround(node, (list) => field(list, "paths"))?.parameters[0];
    const page = passedExpression(attribute(node, "element"));
    const tag = page === undefined ? undefined : tagOf(page);
    const local = tag !== undefined && ts.isIdentifier(tag) ? lookup(tag, scope) : undefined;
    const drawn =
      local?.kind === "local" && local.element === undefined ? local.decl.initializer : undefined;
    const parents = drawnIn(program, node);
    let why: string | undefined;
    if (path === undefined || paramOf(passedExpression(attribute(node, "path"))) !== path) {
      why = "takes its path from no map over its entry's paths";
    } else if (
      page === undefined ||
      drawn === undefined ||
      !ts.isElementAccessExpression(drawn) ||
      !resolves(drawn.expression, ROUTE_COMPONENTS_ID) ||
      !field(drawn.argumentExpression, "id")
    ) {
      why = "draws no ROUTE_COMPONENTS[<entry>.id] of route-table.tsx as its element";
    } else if (parents.length === 0) {
      why = "is drawn by no component the census reads";
    }
    if (why === undefined && page !== undefined) {
      read.push({ page, parents, route: node });
    } else {
      unread.add(
        `${where(node)}: the <Route> in the map over ROUTES ${why}, so the census cannot say which page it draws where`
      );
    }
  };
  visit(app.sf);
  if (inMap === 0) {
    unread.add(`${APP}: no <Route> in a map over ROUTES, so the census places no page of ROUTES`);
  }
  if (read.length > 1) {
    for (const { route } of read) {
      unread.add(
        `${where(route)}: one of ${read.length} <Route> elements in a map over ROUTES, where the census reads one`
      );
    }
  }
  return read.length === 1 ? read[0] : undefined;
}

function routeWalk(route: ts.Node, paths: readonly string[], parent: Comp): Walked {
  return {
    items: paths.map(
      (path): Item => ({
        at: where(route),
        deps: [],
        expression: `<Route path=${JSON.stringify(path)}>`,
        inside: false,
        kind: "route",
        route: true,
        unit: parent,
      })
    ),
    receivers: new Set(),
    unread: [],
  };
}

interface UnfollowedDrawing {
  readonly drawnAt: string;
  readonly why: string;
}

const UNFOLLOWED_DRAWINGS: Readonly<Record<string, UnfollowedDrawing>> = {
  "features/dashboard/DashboardTab.tsx#DashboardTab": {
    drawnAt:
      "`<DashboardTab>` in ViewDashboardSlot (features/issue-page/slots/view-dashboard.tsx) and in IssueDetail (features/issue/IssuePage.tsx)",
    why: "each draws a `lazy(() => import(…))` constant that loads the module's default export, with no `.then`, and the census resolves a lazy() constant only through `.then((module) => ({ default: module.<Name> }))` (`lazyTarget` in program.ts)",
  },
  "features/issue-page/slots/view-threads.tsx#ViewThreadsSlot": {
    drawnAt:
      "`<View>` in StageSlot (features/issue-page/slots/stage.tsx), where `View` is `views[preset]` and the prop `views` defaults to the record `VIEW_SLOTS`",
    why: "the census counts as a use only an element whose tag names a component of a module (`tagComp` in program.ts), not a local read out of a record of components",
  },
};

export function readTrees(program: Program): Trees {
  const edges = new Map<ts.Node, Map<string, Edge>>();
  const routePlaces = new Map<string, Map<string, Edge>>();
  const wanted = new Map<string, Set<string>>();
  const hostsOf = new Map<string, Set<string>>();
  const unread = new Set<string>();
  const routePaths = readRoutePaths(program, unread);
  const routeDrawing = readRouteDrawing(program, unread);
  const unfollowedReached = new Set<string>();
  const unreadAbove = (walked: Walked, above: string) => {
    for (const line of walked.unread) unread.add(`${line}, above ${above}`);
  };

  const climb = (
    startId: string,
    props: ReadonlySet<string>,
    host: string,
    upTo: ReadonlySet<string> | undefined
  ) => {
    const queue: { id: string; props: Set<string> }[] = [{ id: startId, props: new Set(props) }];
    for (let step = queue.shift(); step !== undefined; step = queue.shift()) {
      if (upTo?.has(step.id) === true) continue;
      const labels = hostsOf.get(step.id) ?? new Set<string>();
      const newHost = !labels.has(host);
      labels.add(host);
      hostsOf.set(step.id, labels);
      const known = wanted.get(step.id) ?? new Set<string>();
      const fresh = [...step.props].filter((prop) => !known.has(prop)).sort();
      for (const prop of fresh) known.add(prop);
      wanted.set(step.id, known);
      if (fresh.length === 0 && !newHost) continue;
      const child = program.comps.get(step.id) as Comp;
      const reach = (
        places: Map<string, Edge>,
        element: ts.Node,
        parent: Comp | undefined,
        walk: (drawer: Comp) => Walked
      ) => {
        const reached = places.get(parent?.id ?? "");
        const edge: Edge = reached ?? {
          child,
          element,
          hosts: new Set(),
          lines: [],
          parent,
          routed: false,
          walked: parent === undefined ? undefined : walk(parent),
        };
        if (reached === undefined) places.set(parent?.id ?? "", edge);
        edge.hosts.add(host);
        const { walked } = edge;
        if (parent === undefined || walked === undefined) return;
        const next = new Set<string>();
        if (reached === undefined) {
          const items: Item[] = [];
          const key = attribute(element, "key");
          if (key?.initializer !== undefined) {
            items.push({
              at: where(key),
              deps: dependsOn(key.initializer, parent),
              expression: `<${child.name} ${text(key)}>`,
              inside: false,
              kind: "key",
              unit: parent,
            });
          }
          for (const spread of spreads(element)) {
            items.push({
              at: where(spread),
              deps: dependsOn(spread.expression, parent),
              expression: `<${child.name} ${text(spread)}>`,
              inside: false,
              kind: "address prop",
              unit: parent,
            });
          }
          unreadAbove(walked, `<${child.name}> in ${parent.name}`);
          for (const item of [...items, ...walked.items]) {
            if (item.route) edge.routed = true;
            for (const prop of propsRead(item)) next.add(prop);
            addLine(edge.lines, item);
          }
        }
        for (const prop of fresh) {
          const passed = attribute(element, prop);
          if (passed === undefined) continue;
          const line: Item = {
            at: where(passed),
            deps: passed.initializer === undefined ? [] : dependsOn(passed.initializer, parent),
            expression: text(passed),
            inside: false,
            kind: "address prop",
            unit: parent,
          };
          for (const name of propsRead(line)) next.add(name);
          addLine(edge.lines, line);
        }
        if (!edge.routed) queue.push({ id: parent.id, props: next });
      };
      const paths = routePaths.get(step.id);
      if (paths !== undefined && routeDrawing !== undefined) {
        const { page, parents, route } = routeDrawing;
        const places = routePlaces.get(step.id) ?? new Map<string, Edge>();
        routePlaces.set(step.id, places);
        for (const parent of parents) {
          reach(places, page, parent, (drawer) => routeWalk(route, paths, drawer));
        }
      }
      const uses = program.usesById.get(step.id) ?? [];
      if (paths === undefined && uses.length === 0) {
        if (UNFOLLOWED_DRAWINGS[step.id] !== undefined) {
          unfollowedReached.add(step.id);
        } else {
          unread.add(
            `${where(child.cls ?? child.fn)}: ${child.name}, drawn by no element the census reads and no page of ROUTES, above ${host}`
          );
        }
      }
      for (const use of uses) {
        const parents: (Comp | undefined)[] = drawnIn(program, use.element);
        if (parents.length === 0) {
          if (!atTopLevel(use.element)) {
            unread.add(
              `${where(use.element)}: <${child.name}>, drawn by no component the census reads, above ${host}`
            );
          }
          parents.push(undefined);
        }
        const places = edges.get(use.element) ?? new Map<string, Edge>();
        edges.set(use.element, places);
        for (const parent of parents) {
          reach(places, use.element, parent, (drawer) => walkUp(program, use.element, drawer));
        }
      }
    }
  };

  const placedMounts: Placed[] = [];
  for (const field of DRAFT_FIELDS) {
    if ("component" in field) {
      const comp = program.comps.get(field.component);
      if (comp === undefined) throw new Error(`${field.component} not found`);
      const props = [...readAddressProps(comp, field.homes), "key"].sort();
      for (const { element } of program.usesById.get(comp.id) ?? []) {
        const hosts = drawnIn(program, element);
        if (hosts.length === 0) {
          unread.add(`${where(element)}: <${comp.name}>, drawn by no component the census reads`);
        }
        for (const host of hosts) {
          const address = passedLines(element, host, props);
          placedMounts.push({
            address,
            element,
            host,
            naming: field.sendName,
            upTo: field.upTo,
            walked: walkUp(program, element, host),
          });
        }
      }
      for (const ref of moduleRefs(program, comp.id)) {
        unread.add(`${where(ref)}: ${comp.name}, read as a value, not drawn as an element`);
      }
      continue;
    }
    const decl = declOf(program, field.hook);
    const fn = decl === undefined ? undefined : componentFunction(decl);
    if (decl === undefined || fn === undefined) throw new Error(`${field.hook} not found`);
    const hook = field.hook.slice(field.hook.lastIndexOf("#") + 1);
    const props = readAddressProps({ fn, mod: modOf(program, decl) }, field.homes);
    for (const element of handled(program, field.handle)) {
      const shown = `<${text(tagOf(element) as ts.Node)} ${field.handle}>`;
      const hosts = drawnIn(program, element);
      if (hosts.length === 0) {
        unread.add(`${where(element)}: ${shown}, drawn by no component the census reads`);
      }
      for (const host of hosts) {
        const address = [
          ...passedLines(element, host, ["key"]),
          ...formLines(program, host, hook, props, field.formProp),
        ];
        if (address.every((line) => line.kind === "key")) {
          unread.add(
            `${where(element)}: ${shown} in ${host.name}, which hands ${hook} nowhere the census can see`
          );
        }
        placedMounts.push({
          address,
          element,
          host,
          naming: field.handle,
          upTo: field.upTo,
          walked: walkUp(program, element, host),
        });
      }
    }
  }
  const mounts = mountNames(placedMounts);
  const items: TreeItem[] = [];
  for (const mount of mounts) {
    unreadAbove(mount.walked, mount.name);
    const lines: Item[] = [...mount.address];
    const carried = new Set<string>();
    for (const line of lines) {
      for (const name of propsRead(line)) carried.add(name);
    }
    for (const item of mount.walked.items) {
      for (const name of propsRead(item)) carried.add(name);
      addLine(lines, item);
    }
    for (const line of lines) {
      if (!isTreeKind(line.kind)) continue;
      items.push({
        at: line.at,
        expression: line.expression,
        host: line.unit.name,
        kind: line.kind,
        mount: mount.name,
        mounts: [mount.name],
      });
    }
    climb(mount.host.id, carried, mount.name, mount.upTo);
  }
  for (const id of Object.keys(UNFOLLOWED_DRAWINGS)) {
    if (unfollowedReached.has(id)) continue;
    const why =
      (program.usesById.get(id) ?? []).length > 0 || routePaths.has(id)
        ? "the census now sees it drawn"
        : "no climb reaches it";
    unread.add(
      `${id}: an entry of UNFOLLOWED_DRAWINGS (composer-census/trees.ts), but ${why}: take it off the list`
    );
  }
  const allEdges = [...edges.values(), ...routePlaces.values()].flatMap((places) => [
    ...places.values(),
  ]);
  for (const edge of allEdges) {
    for (const line of edge.lines) {
      if (!isTreeKind(line.kind)) continue;
      items.push({
        at: line.at,
        expression: line.expression,
        host: line.unit.name,
        kind: line.kind,
        mount: edge.child.name,
        mounts: [...edge.hosts],
      });
    }
  }
  return { edges: allEdges, items, mounts, program, unread: [...unread] };
}
