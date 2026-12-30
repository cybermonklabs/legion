export MJ_PACKAGE=$PWD
seq 0 41 | xargs -P 14 -I{} sh -c 'cp -r mj-run /tmp/k{} && python3 -I /tmp/k{}/plants.py /tmp/k{} {} > /tmp/out{} 2>&1'
for i in $(seq 0 41); do grep -v "^ " /tmp/out$i | cut -c1-260; done
echo "found $(cat /tmp/out* | grep -c FOUND)"
