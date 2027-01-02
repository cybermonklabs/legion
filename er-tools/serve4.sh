set -u
here=$(git rev-parse --show-toplevel); W=$here/er-serve; export W; mkdir -p "$W/out" "$W/gen" "$W/trees"; echo er-serve >> "$here/.git/info/exclude"
here=$(git rev-parse --show-toplevel); cd "$here"
origin=https://github.com/cybermonklabs/legion.git
echo aW1wb3J0IHsgY3JlYXRlUmVhZFN0cmVhbSB9IGZyb20gIm5vZGU6ZnMiOwppbXBvcnQgeyBjcmVhdGVJbnRlcmZhY2UgfSBmcm9tICJub2RlOnJlYWRsaW5lIjsKY29uc3Qgcm9vdCA9IGAke3Byb2Nlc3MuZW52LkNIRUNLT1VUID8/ICIvbGVnaW9uL3NjcmF0Y2gvdG1wL2VyLXd0In0vcGFja2FnZXMvcHJvb2YtZWRpdG9yL2A7CmNvbnN0IHsgY3JlYXRlU2VydmVyVGV4dCB9ID0gYXdhaXQgaW1wb3J0KGAke3Jvb3R9c3JjL3NlcnZlci10ZXh0LmpzYCk7CmNvbnN0IHsgc2VydmVyQmxvY2tTY2hlbWEgfSA9IGF3YWl0IGltcG9ydChgJHtyb290fXRlc3RzL2Jsb2NrLXNjaGVtYS1maXh0dXJlLnRzYCk7CmNvbnN0IHsgY29tcGFyZUVkaXQgfSA9IGF3YWl0IGltcG9ydChgJHtyb290fXRlc3RzL3JlY29yZGVkLWVkaXRzLnRzYCk7CmNvbnN0IFtmaWxlLCBraW5kcyA9ICIiLCBzaG93ID0gIjMiLCB3YXlzID0gIndob2xlIl0gPSBwcm9jZXNzLmFyZ3Yuc2xpY2UoMik7CmNvbnN0IHdhbnRlZCA9IGtpbmRzID8ga2luZHMuc3BsaXQoIiwiKSA6IHVuZGVmaW5lZDsKY29uc3QgdGV4dCA9IGF3YWl0IGNyZWF0ZVNlcnZlclRleHQoc2VydmVyQmxvY2tTY2hlbWEpOwpjb25zdCBjb3VudHMgPSBuZXcgTWFwPHN0cmluZywgbnVtYmVyPigpOwpjb25zdCBmYXVsdHMgPSBuZXcgTWFwPHN0cmluZywgeyBlZGl0OiBhbnk7IG1lc3NhZ2U6IHN0cmluZzsgY291bnQ6IG51bWJlciB9PigpOwpjb25zdCBhZGQgPSAoa2V5OiBzdHJpbmcpID0+IGNvdW50cy5zZXQoa2V5LCAoY291bnRzLmdldChrZXkpID8/IDApICsgMSk7CmNvbnN0IFtmaXJzdCwgbW9zdF0gPSAocHJvY2Vzcy5lbnYuUk9XUyA/PyAiMC0xZTkiKS5zcGxpdCgiLSIpLm1hcChOdW1iZXIpOwpsZXQgcm93ID0gLTE7CmZvciBhd2FpdCAoY29uc3QgbGluZSBvZiBjcmVhdGVJbnRlcmZhY2UoeyBpbnB1dDogY3JlYXRlUmVhZFN0cmVhbShmaWxlLCB7IGhpZ2hXYXRlck1hcms6IDEgPDwgMTggfSkgfSkpIHsKICByb3crKzsKICBpZiAocm93IDwgZmlyc3QpIGNvbnRpbnVlOwogIGlmIChyb3cgPj0gbW9zdCkgYnJlYWs7CiAgaWYgKHJvdyAlIDUwID09PSA0OSkgQnVuLmdjKHRydWUpOwogIGlmICghbGluZSkgY29udGludWU7CiAgY29uc3QgZWRpdCA9IEpTT04ucGFyc2UobGluZSk7CiAgY29uc3Qgc2hhcGVzOiBzdHJpbmdbXSA9IGVkaXQuc2hhcGVzID8/IGVkaXQub3BzLm1hcCgob3A6IGFueSkgPT4gb3Aub3ApOwogIGlmICh3YW50ZWQgJiYgIXNoYXBlcy5ldmVyeSgoc2hhcGUpID0+IHdhbnRlZC5pbmNsdWRlcyhzaGFwZSkgfHwgd2FudGVkLmluY2x1ZGVzKHNoYXBlLnNwbGl0KCI6IilbMF0pKSkgY29udGludWU7CiAgZm9yIChjb25zdCB3YXkgb2Ygd2F5cy5zcGxpdCgiLCIpKSB7CiAgICB0cnkgewogICAgICBsZXQgaGVsZCA9IGVkaXQ7CiAgICAgIHRyeSB7CiAgICAgICAgY29tcGFyZUVkaXQodGV4dCwgZWRpdCwgd2F5IGFzIGFueSk7CiAgICAgIH0gY2F0Y2ggKGVycm9yKSB7CiAgICAgICAgaGVsZCA9IChlZGl0Lm90aGVycyA/PyBbXSkuZmluZCgob3RoZXI6IGFueSkgPT4gewogICAgICAgICAgdHJ5IHsKICAgICAgICAgICAgY29tcGFyZUVkaXQodGV4dCwgeyAuLi5lZGl0LCBhbnN3ZXI6IG90aGVyLmFuc3dlciwgcmVmdXNlZDogb3RoZXIucmVmdXNlZCB9LCB3YXkgYXMgYW55KTsKICAgICAgICAgICAgcmV0dXJuIHRydWU7CiAgICAgICAgICB9IGNhdGNoIHsKICAgICAgICAgICAgcmV0dXJuIGZhbHNlOwogICAgICAgICAgfQogICAgICAgIH0pOwogICAgICAgIGlmIChoZWxkID09PSB1bmRlZmluZWQpIHRocm93IGVycm9yOwogICAgICAgIGFkZCgid2hvc2Ugd29yZHMgYXJlIHRleHQiKTsKICAgICAgfQogICAgICBhZGQoaGVsZC5hbnN3ZXIucmVmdXNhbCA9PT0gdW5kZWZpbmVkID8gInNhbWUiIDogaGVsZC5yZWZ1c2VkID8gInNhbWUgcmVmdXNhbCIgOiAicmVmdXNlZCBieSB0aGUgc2VydmVyIik7CiAgICB9IGNhdGNoIChlcnJvcjogYW55KSB7CiAgICAgIGFkZChgRkFVTFQgJHtzaGFwZXMuam9pbigiICIpfWApOwogICAgICBjb25zdCBtZXNzYWdlID0gU3RyaW5nKGVycm9yLm1lc3NhZ2UpLnJlcGxhY2UoL1x4MWJcW1swLTk7XSptL2csICIiKTsKICAgICAgY29uc3QgY2hhbmdlZCA9IG1lc3NhZ2Uuc3BsaXQoIlxuIikuZmlsdGVyKChsaW5lKSA9PiAvXlstK10gKlteIF0vLnRlc3QobGluZSkgJiYgIS9eWy0rXSAoRXhwZWN0ZWR8UmVjZWl2ZWQpLy50ZXN0KGxpbmUpKTsKICAgICAgY29uc3QgYXNrZWQgPSBbLi4ubWVzc2FnZS5tYXRjaEFsbCgvImlzIjoiKFteIl0qKSIvZyldLm1hcCgoWywgbmVlZF0pID0+IG5lZWQpLmpvaW4oIiwiKTsKICAgICAgY29uc3Qgd2hhdCA9IG1lc3NhZ2Uuc3RhcnRzV2l0aCgiYXNrZWQgdG9vIG9mdGVuIikgPyBgYXNrZWQgdG9vIG9mdGVuICR7YXNrZWR9YCA6IGNoYW5nZWQubGVuZ3RoID4gMCA/IGNoYW5nZWQuc2xpY2UoMCwgNCkubWFwKChsaW5lKSA9PiBsaW5lLnJlcGxhY2UoLyArL2csICIgIikpLmpvaW4oIiIpIDogbWVzc2FnZS5zcGxpdCgiXG4iKVswXS5yZXBsYWNlKC8iKD86W14iXFxdfFxcLikqIi9nLCAnIuKApiInKS5zbGljZSgwLCAxMzApOwogICAgICBjb25zdCBrZXkgPSBgJHt3YXl9IHwgJHtlZGl0LmFuc3dlci5yZWZ1c2FsID8gInJlZnVzZWQiIDogImFjY2VwdGVkIn0gfCAke3doYXR9YDsKICAgICAgY29uc3QgaGVsZCA9IGZhdWx0cy5nZXQoa2V5KTsKICAgICAgY29uc3Qgc2l6ZSA9IEpTT04uc3RyaW5naWZ5KGVkaXQuZG9jdW1lbnQpLmxlbmd0aCArIDQwICogZWRpdC5vcHMubGVuZ3RoOwogICAgICBpZiAoIWhlbGQgfHwgc2l6ZSA8IEpTT04uc3RyaW5naWZ5KGhlbGQuZWRpdC5kb2N1bWVudCkubGVuZ3RoICsgNDAgKiBoZWxkLmVkaXQub3BzLmxlbmd0aCkgZmF1bHRzLnNldChrZXksIHsgZWRpdCwgbWVzc2FnZSwgY291bnQ6IChoZWxkPy5jb3VudCA/PyAwKSArIDEgfSk7CiAgICAgIGVsc2UgaGVsZC5jb3VudCsrOwogICAgfQogIH0KfQpjb25zb2xlLmxvZyhbLi4uY291bnRzXS5zb3J0KChhLCBiKSA9PiBiWzFdIC0gYVsxXSkuZmlsdGVyKChba2V5XSkgPT4gIWtleS5zdGFydHNXaXRoKCJGQVVMVCIpKS5tYXAoKFtrZXksIGNvdW50XSkgPT4gYCR7Y291bnR9ICR7a2V5fWApLmpvaW4oIlxuIikpOwpmb3IgKGNvbnN0IFtrZXksIHsgZWRpdCwgbWVzc2FnZSwgY291bnQgfV0gb2YgWy4uLmZhdWx0c10uc29ydCgoYSwgYikgPT4gYlsxXS5jb3VudCAtIGFbMV0uY291bnQpLnNsaWNlKDAsIE51bWJlcihzaG93KSkpIHsKICBjb25zb2xlLmxvZyhgXG49PT09ICR7Y291bnR9IMOXICR7a2V5fVxuJHtlZGl0Lm5hbWV9ICR7SlNPTi5zdHJpbmdpZnkoZWRpdC5vcHMpfVxud2FudCByZWZ1c2FsOiAke2VkaXQuYW5zd2VyLnJlZnVzYWwgPz8gIi0ifVxuJHttZXNzYWdlLnNsaWNlKDAsIDE4MDApfVxuJHtKU09OLnN0cmluZ2lmeShlZGl0LmRvY3VtZW50KS5zbGljZSgwLCAxNTAwKX1gKTsKfQo= | base64 -d > "$W/gen.ts"
echo aW1wb3J0IHsgcmVhZEZpbGVTeW5jLCB3cml0ZUZpbGVTeW5jIH0gZnJvbSAibm9kZTpmcyI7CmNvbnN0IHBhdGggPSBwcm9jZXNzLmFyZ3ZbMl07CmxldCBzb3VyY2UgPSByZWFkRmlsZVN5bmMocGF0aCwgInV0ZjgiKTsKY29uc3Qgc3dhcCA9IChmcm9tOiBzdHJpbmcsIHRvOiBzdHJpbmcpID0+IHsKICBpZiAoc291cmNlLnNwbGl0KGZyb20pLmxlbmd0aCAhPT0gMikgdGhyb3cgbmV3IEVycm9yKGBub3Qgb25jZTogJHtmcm9tfWApOwogIHNvdXJjZSA9IHNvdXJjZS5yZXBsYWNlKGZyb20sICgpID0+IHRvKTsKfTsKc3dhcCgibWFkZS5HdWFyZCA9IGd1YXJkKGdlbi5HdWFyZChkb2MpKSIsICJtYWRlLkd1YXJkID0gdW5ndWFyZGVkKCkiKTsKc3dhcCgnXHRSZWZ1c2VkICAqcmVmdXNlZEpTT04gICAgICAgICAgIGBqc29uOiJyZWZ1c2VkLG9taXRlbXB0eSJgXG4nLCAnXHRSZWZ1c2VkICAqcmVmdXNlZEpTT04gICAgICAgICAgIGBqc29uOiJyZWZ1c2VkLG9taXRlbXB0eSJgXG5cdE90aGVycyAgIFtdZWRpdCAgICAgICAgICAgICAgICAgYGpzb246Im90aGVycyxvbWl0ZW1wdHkiYFxuJyk7CnN3YXAoIlx0c2Vjb25kIDo9IHRpbWVkKDEsIGZ1bmMoKSIsIGBcdGlmICFyZWNvcmRlZCAmJiBtYWRlLmVyciA9PSBuaWwgewoJCWlmIGFza2VkLlJlZnVzZWQsIG1hZGUuZXJyID0gcmVmdXNlZE9mKGFza2VkLk5hbWUsIGFza2VkLkFuc3dlci5SZWZ1c2FsKTsgbWFkZS5lcnIgIT0gbmlsIHsKCQkJcmV0dXJuIG1hZGUKCQl9CgkJb3BlbnMgOj0gYXNrZWQub3BlbnNCbG9ja3MoKQoJCWZvciBjaG9zZW4gOj0gMTsgY2hvc2VuIDwgMTw8bGVuKG9wZW5zKTsgY2hvc2VuKysgewoJCQlvdGhlciA6PSBlZGl0e09wczogW11tb2RlbC5FZGl0T3B7fX0KCQkJd2hvbGUgOj0gYXNrZWQKCQkJZm9yIGF0LCBpbmRleCA6PSByYW5nZSBvcGVucyB7CgkJCQlpZiBjaG9zZW4mKDE8PGF0KSAhPSAwIHsKCQkJCQl3aG9sZS5Bc1RleHQgPSBhcHBlbmQod2hvbGUuQXNUZXh0LCBpbmRleCkKCQkJCX0KCQkJfQoJCQlpZiBvdGhlci5BbnN3ZXIsIG1hZGUuZXJyID0gd2hvbGUuYW5zd2VyZWRJbkdvKGN0eCk7IG1hZGUuZXJyICE9IG5pbCB7CgkJCQlyZXR1cm4gbWFkZQoJCQl9CgkJCWlmIG90aGVyLlJlZnVzZWQsIG1hZGUuZXJyID0gcmVmdXNlZE9mKGFza2VkLk5hbWUsIG90aGVyLkFuc3dlci5SZWZ1c2FsKTsgbWFkZS5lcnIgIT0gbmlsIHsKCQkJCXJldHVybiBtYWRlCgkJCX0KCQkJYXNrZWQuT3RoZXJzID0gYXBwZW5kKGFza2VkLk90aGVycywgb3RoZXIpCgkJfQoJfQoJc2Vjb25kIDo9IHRpbWVkKDEsIGZ1bmMoKWApOwp3cml0ZUZpbGVTeW5jKHBhdGgsIHNvdXJjZSk7Cg== | base64 -d > "$W/patch-gen.ts"
echo "== install"; bun install --frozen-lockfile --ignore-scripts >$W/out/install.log 2>&1 || tail -20 $W/out/install.log
echo "== generate"
(
  cd packages/envoy
  bun "$W/patch-gen.ts" internal/dispatch/docs/editcompare/edits_test.go
  for kinds in delete_row,delete_column delete retype insert move replace; do
    EDITS_WRITE=$W/gen/gen-${kinds%%,*}.jsonl EDITS_KINDS=$kinds EDITS_COUNT=${COUNT:-1500} EDITS_SEED=41 go test -count=1 -tags testhooks ./internal/dispatch/docs/editcompare -run '^TestEachEditGetsOneAnswer$' 2>&1 | tail -3 | cut -c1-300
  done
)
ls -la $W/gen; git checkout -q -- packages/envoy
run() {
  branch=$1; commit=$2; tree=$W/trees/$1
  [ -d "$tree" ] || { git worktree add -q --detach "$tree" HEAD; for d in . packages/*; do [ -d "$here/$d/node_modules" ] && [ -d "$tree/$d" ] && cp -al "$here/$d/node_modules" "$tree/$d/node_modules"; done; }
  git -C "$tree" checkout -q -f --detach "$commit" && git -C "$tree" clean -fdq -e node_modules
  out=$W/out/$branch; rm -rf "$out"; mkdir -p "$out"
  cd "$tree/packages/proof-editor"
  cp -n "$here"/packages/contracts/src/generated/* ../contracts/src/generated/ 2>/dev/null
  git show -s --format=%B "$commit" | sed -n 's/^tools: //p' > "$out/tools"
  show=$(git show -s --format=%B "$commit" | sed -n 's/^show: //p'); ways=$(git show -s --format=%B "$commit" | sed -n 's/^ways: //p'); only=$(git show -s --format=%B "$commit" | sed -n 's/^only: //p')
  rules=$(tr -d '[]" \n' < ../envoy/internal/dispatch/docs/editcompare/testdata/ruled.json)
  for file in $W/gen/gen-*.jsonl; do
    kind=$(basename "$file" .jsonl); kind=${kind#gen-}
    case ",$rules," in *",$kind,"*) ;; *) continue ;; esac
    [ -z "$only" ] || case " $only " in *" $kind "*) ;; *) continue ;; esac
    CHECKOUT=$tree timeout 600 bun $W/gen.ts "$file" '' "${show:-8}" "${ways:-whole}" > "$out/gen-$kind" 2>&1 &
  done
  timeout 300 bun test tests/edit-rules.test.ts 2>&1 | grep -v '^(pass)\|^(skip)' > "$out/table" &
  (bunx --no-install biome check --write --diagnostic-level=warn --max-diagnostics=none src/edit-rules src/*.ts scripts/edit-peer.ts tests/edit-rules.test.ts tests/recorded-edits.ts > "$out/biome" 2>&1) &
  (timeout 300 bun run typecheck > "$out/types" 2>&1) &
  wait
  git diff -- . > "$out/biome.patch"
  echo "#### $branch $commit"
  for part in types biome table; do echo "---- $branch $part"; grep -v '^(pass)' "$out/$part" | tail -n "${LINES_OF:-60}" | cut -c1-700; done
  echo "---- $branch patch"; gzip -9c "$out/biome.patch" | base64 -w0; echo
  for part in "$out"/gen-*; do echo "---- $branch $(basename "$part")"; head -c "${MOST:-16000}" "$part"; echo; done
  echo "#### end $branch $commit"
  cd "$here"
}
declare -A seen
echo "== serving"
idle=0
while [ "$idle" -lt 1500 ]; do
  new=0
  while read -r commit ref; do
    branch=${ref#refs/heads/infra-8402/}
    [ "${seen[$branch]:-}" = "$commit" ] && continue
    seen[$branch]=$commit; new=1
    git fetch -q --depth=1 "$origin" "$commit" 2>&1 | tail -2
    started=$SECONDS; run "$branch" "$commit"; echo "took $((SECONDS - started)) s"
  done < <(git ls-remote "$origin" 'refs/heads/infra-8402/edits-*-try' 2>/dev/null)
  if [ "$new" = 1 ]; then idle=0; else idle=$((idle + 1)); sleep 6; fi
  ls $W/out/stop >/dev/null 2>&1 && break
done
echo "== done"
