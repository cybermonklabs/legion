# live.sh: the look at Done in production, WebKit first. It first says which commit production serves.
cd $TMPDIR/t2/prod; C=$(curl -sS -m 15 $DISPATCH_URL/healthz | python3 -I -c 'import json,sys; print(json.load(sys.stdin)["commit"])'); git -C $TMPDIR/base fetch -q https://github.com/cybermonklabs/legion main
echo "production serves $C"; for m in 7abdb65483fd 424c478c2916 a14cc4c7ec9a 69c15595d34f; do git -C $TMPDIR/base merge-base --is-ancestor $m $C && echo "  holds $m" || echo "  LACKS $m"; done
for e in ${ENGINES:-webkit chromium}; do ENGINE=$e PLAYWRIGHT_BROWSERS_PATH=$([ $e = webkit ] && echo /legion/scratch/tmp/pw || echo /legion/scratch/cache/ms-playwright) bash run.sh plook.mjs 170 2>&1 | grep -v "^dispatch proxy" | cut -c1-600; done
