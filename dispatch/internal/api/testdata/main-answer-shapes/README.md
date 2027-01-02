# The shapes of main's answers

These files are the baseline of `TestAClientOfMainReadsTheTreeAndTheReferencesAsBefore` in `../../architecture_dependency_kinds_test.go`.
Each file is the shape of production Dispatch's answer to one read of that test's table `clientOfMainReads`, and is named after that read.
A shape lists each key path of the answer with the JSON type at that path, and holds no value.

## The reads

The table gives the target of each read.
A read whose file name ends in `-dashboard.shape.json` sends the header `Dispatch-Trees: 1`, as Dispatch's dashboard does.

## How to make a file again

1. Save production's JSON answer to the read as `answer.json`.

2. Write its shape:

   ```sh
   jq -c '[paths as $p | {path: ($p | map(if type=="number" then "[]" else . end) | join(".")), type: (getpath($p) | type)}] | unique' answer.json > <read>.shape.json
   ```

3. For a references read, add the `state` and `visibility` paths that "The form" names.
   `<list>` is `edges` for a read of `/api/v1/references` and `items` for one of `/api/v2/references`:

   ```sh
   jq -c --arg list <list> '. + [("node", "\($list).[].node") as $node | ("state", "visibility") as $field | {path: "\($node).\($field)", type: "string"}] | unique' <read>.shape.json > shape.json && mv shape.json <read>.shape.json
   ```

4. From the repository root, lay the file out with Biome's formatter:

   ```sh
   bunx biome format --write packages/envoy/internal/dispatch/api/testdata/main-answer-shapes/<read>.shape.json
   ```

## The form

Every path is kept, so a false, a null and an empty list or object keep their paths.

An array index is written `[]`.
A key of a map that holds data rather than a field name would be written `{}`; these answers hold no such key.

The five references files also hold `state` and `visibility` at the node and at each edge's node.
`model.GraphNode` answers both for a component, and no answer saved from production held them.

## Other files

The test refuses any other file in this directory.
It skips this README by name.
