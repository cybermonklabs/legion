export function foldPerson(login: string): string {
  return login.replace(/[A-Z]/g, (letter) => letter.toLowerCase());
}
