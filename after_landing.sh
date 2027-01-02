# after_landing.sh <main with #22047>: the six commits and Reread on that main, pushed. Prints each new SHA; stops at a conflict.
K=/legion/scratch/tmp/keyed U=https://github.com/cybermonklabs/legion M=$1 Q=ee77cf469ba0001c561fb56040d5825a8020aa3b H=77ef744a1c4366ce7a0031478e94b033749d3e33; cd $K
git -C ../clones/pr1-merge fetch -q --no-auto-maintenance --no-tags --filter=blob:none $U +$M:refs/scratch/landed || exit 1
bash src/carry_chain.sh $Q $M $(git -C ../clones/pr1-merge rev-list --reverse $Q..$H) > l.chain; cat l.chain; N=$(tail -1 l.chain | cut -d' ' -f2); [ ${#N} = 40 ] || exit 1
R=$(git ls-remote $U refs/heads/scratch/operation-reread | cut -f1)
bash src/carry_chain.sh $H $N $(git -C ../clones/pr1-merge rev-list --reverse $H..$R) > l.rr; cat l.rr; S=$(tail -1 l.rr | cut -d' ' -f2); [ ${#S} = 40 ] || exit 1
git -C ../clones/pr1-merge push -q $U +$N:refs/heads/scratch/operation-keyed-for-main +$S:refs/heads/scratch/operation-reread; echo "push $?"
git ls-remote $U refs/heads/scratch/operation-keyed-for-main refs/heads/scratch/operation-reread; date -u +%T
