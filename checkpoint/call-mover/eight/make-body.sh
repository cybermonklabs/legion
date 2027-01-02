A=packages/envoy/internal/dispatch/api; M=$(git rev-parse HEAD); E=$TMPDIR/eight; mkdir -p $E; cp $TMPDIR/split.py $TMPDIR/cut.txt $E/
git worktree add -q --detach $TMPDIR/tool $M && (cd $TMPDIR/tool && git apply $TMPDIR/tool.patch) || { echo "the tool's patch does not apply: RED"; exit 1; }
step "the tool's own tests" sh -c "cd $TMPDIR/tool/tools && go vet ./routecalls && go test -count=1 ./routecalls && go build -o $TMPDIR/rc ./routecalls" || exit 1
git apply --index --3way $TMPDIR/helpers.patch || { echo "the helpers do not apply: RED"; git status --short | head; exit 1; }
git diff --cached --name-only | while read -r f; do echo "$f $(git hash-object -w $f)"; done > $E/helpers.txt; cat $E/helpers.txt; git reset -q
P=(); for f in $(cut -d' ' -f2- $E/cut.txt); do if [ -d $A/$f ]; then P+=(./internal/dispatch/api/$f); else echo "no folder $f"; fi; done
missing=$(cd packages/envoy && for d in internal/dispatch/api/tests/*/; do d=${d%/}; case " ${P[*]} " in *" ./$d "*) ;; *) ls $d/*_test.go > /dev/null 2>&1 && echo $d;; esac; done); echo "folders in no piece: [$(echo $missing)]"
cp $TMPDIR/tool/packages/envoy/routecalls.json packages/envoy/  # the tool works in the module that holds its input
at=$(date +%s); (cd packages/envoy && $TMPDIR/rc -write -input routecalls.json "${P[@]}" > $E/moved-1.txt 2> $E/moved-1.err); s=$?
echo "the tool: exit $s, moved $(grep -c '^moved ' $E/moved-1.txt), $(( $(date +%s) - at )) s"; [ $s = 0 ] || { fail=1; cut -c1-400 $E/moved-1.err | head -20; }
rm packages/envoy/routecalls.json; [ -z "$missing" ] || { fail=1; echo "a folder in no piece: RED"; }
python3 -I $E/split.py . $M count && python3 -I $E/split.py . $M trees || { echo "the cut: RED"; exit 1; }
unformatted=$(gofmt -l $(git diff --name-only)); echo "gofmt: [$unformatted]"; [ -z "$unformatted" ] || fail=1
step "vet [testhooks] with all pieces" sh -c "cd packages/envoy && go vet -tags testhooks ./internal/dispatch/api/apitest/... ./internal/dispatch/api/tests/..."
for h in CreateDocumentComment SeedUnreadIssueThread ReplyToMessage FollowUpMessage; do echo "$h is called in: $(git grep -l "apitest\.$h(" -- $A | xargs -rn1 dirname | sed "s#$A/##" | sort | uniq -c | awk '{print $2":"$1}' | tr '\n' ' ')"; done
echo "requests that stay, by why: $(grep '^left ' $E/moved-1.txt | awk '{print $3}' | sort | uniq -c | tr '\n' ' ')"; grep '^left .* setup ' $E/moved-1.txt | sed 's/^[^ ]* [^ ]* setup [A-Z]* [^ ]* //' | sort | uniq -c | sort -rn | head -12
git diff --binary > $E/all.patch; cat $E/piece-*.json > /dev/null && (cd $E && tar -c all.patch moved-1.txt helpers.txt cut.txt piece-*.json | xz -9e > $TMPDIR/made.tar.xz)
echo "GENERATED-BEGIN made"; base64 -w 4000 $TMPDIR/made.tar.xz; echo "GENERATED-END made"
git worktree remove --force $TMPDIR/tool; echo "END, fail=$fail"; exit $fail
