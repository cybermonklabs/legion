use strict; use warnings;
my ($base, $ours, $theirs, $out) = @ARGV;
sub rows { my ($p) = @_; open my $f, '<', $p or die "$p: $!"; my (@n, %l); while (<$f>) { chomp; next if $_ eq ''; /^\{"name":"([^"]*)"/ or die "no name: " . substr($_, 0, 80); die "twice $1" if $l{$1}; push @n, $1; $l{$1} = $_ } (\@n, \%l) }
my ($bn, $b) = rows($base); my ($on, $o) = rows($ours); my ($tn, $t) = rows($theirs);
my @n = @$on; my %l = %$o;
my $last = '';
for my $n (@$tn) {
  if (!exists $o->{$n}) {
    my ($at) = grep { $n[$_] eq $last } 0 .. $#n;
    splice @n, defined $at ? $at + 1 : 0, 0, $n; $l{$n} = $t->{$n}; print "added $n\n";
  } elsif ($t->{$n} ne $o->{$n}) {
    if (defined $b->{$n} && $b->{$n} eq $t->{$n}) { print "ours $n\n" }
    elsif (defined $b->{$n} && $b->{$n} eq $o->{$n}) { $l{$n} = $t->{$n}; print "theirs $n\n" }
    else { print "BOTH $n\n" }
  }
  $last = $n;
}
open my $f, '>', $out or die; print $f "$l{$_}\n" for @n; close $f; print scalar(@n), " rows\n";
