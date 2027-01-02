use strict; use warnings;
my ($mine, $theirs, $changed) = @ARGV;
sub rows { open my $in, '<', shift or die; my @r; while (<$in>) { /^\{"name":"((?:[^"\\]|\\.)*)"/ or die "row $."; push @r, [$1, $_]; } @r }
open my $c, '<', $changed or die; my %changed = map { chomp; $_ => 1 } <$c>;
my @mine = rows($mine); my %mine = map { $_->[0] => $_->[1] } @mine; my %put;
for (rows($theirs)) { my ($name, $row) = @$_; $put{$name} = 1; print $changed{$name} || !$mine{$name} ? $row : $mine{$name}; }
print $_->[1] for grep { !$put{$_->[0]} } @mine;
