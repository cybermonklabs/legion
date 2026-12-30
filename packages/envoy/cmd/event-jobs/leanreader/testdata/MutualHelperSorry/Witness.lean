import Lean

-- The body of first just names second. The only sorry occurs once in second.seed.
mutual
  theorem first : True := second
  theorem second : True := seed
  where
    seed : True := sorry
end
