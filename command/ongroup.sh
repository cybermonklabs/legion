# ongroup.sh <group sha>: #22648, #22712, #23250 and command-as-of on the group's tree
D=/tmp/cmdr2.q7Ot; G=$1; J="python3 $D/joinsolve.py"; I=INFRA-10462
A=$($J f2d84956c3cbc1d49a63d729544d7159a616663d $G 6e1cf3338262b806c4d92407267887193559fecf - "$I/script-callers" $I/scratch-group-and-scripts) || exit 1; echo "scripts $A"
S=$($J 59277aff5742c2861c67c556bfd40d894bc7e076 39af1c71b637b7e0ba8a36c2eb5221f0956ff2cb $A $D/solvers/sc_command.py "the group and #22648" $I/scratch-command-on-group) || exit 1; echo "command $S"
B=$($J 11a28c41a59d9b3ce3b86a83c4eb684e349ba390 $S 7869826d8e5500cdd11c00dda683fc0f3cfb4d49 - "$I/scratch-asof-on-group") || exit 1; echo "with-asof $B"
python3 $D/pick.py $B be9645ade7650e6d6ea3958e0dea3ec061279444 ae3ed7728b4aed1534b0cba0a4318402a5bd0c58 $D/solvers/sc_asof.py $D/c1.msg $I/scratch-command-as-of-on-group
