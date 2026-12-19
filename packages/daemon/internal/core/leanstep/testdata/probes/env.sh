T=/mnt/scratch/sami/session-tmp/LeanCoreSpike
P=$T/lean-4.35.0-linux
W=/mnt/nvme/sami/worktrees/legion/lean-core-spike
export PATH=$P/bin:$PATH
export GOCACHE=/mnt/scratch/sami/gocache
export GOTMPDIR=/mnt/nvme/sami/session-tmp/LeanCoreSpike/gotmp TMPDIR=$T/tmp
export CGO_ENABLED=1
export CGO_CFLAGS="-I$P/include"
export CGO_LDFLAGS="$T/lib/WorkflowLink-fixed.a -L$P/lib/lean -L$P/lib -Wl,--start-group -lInit -lleanrt -Wl,--end-group -l:libc++.a -l:libc++abi.a -l:libgmp.a -l:libuv.a -lpthread -ldl -lm -lrt"
