# patch-check.sh: each stored fault that touches a file which part 6 changes, tried on pt as the apply test does
cd /legion/scratch/tmp/impl/judge-prog/pt || exit 2
while read -r f; do o=$(patch -p1 --batch --forward --dry-run -d . -i "$f" 2>&1) || echo "FAIL $f: $(echo "$o" | grep -v '^checking' | tr '\n' ' ' | cut -c1-200)"; done < ../mine.txt
echo "tried $(wc -l < ../mine.txt)"
