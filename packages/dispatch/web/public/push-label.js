const storeName = "settings";
const labelKey = "device-label";

function openPushSettings() {
  return new Promise((resolve, reject) => {
    const request = indexedDB.open("dispatch-push", 1);
    request.onupgradeneeded = () => request.result.createObjectStore(storeName);
    request.onsuccess = () => resolve(request.result);
    request.onerror = () => reject(request.error);
  });
}

async function writeEnrollment(enrollment) {
  const database = await openPushSettings();
  try {
    await new Promise((resolve, reject) => {
      const transaction = database.transaction(storeName, "readwrite");
      transaction.oncomplete = () => resolve();
      transaction.onabort = () => reject(transaction.error);
      const settings = transaction.objectStore(storeName);
      if (enrollment === null) settings.delete(labelKey);
      else settings.put(enrollment, labelKey);
    });
  } finally {
    database.close();
  }
}

async function readEnrollment() {
  const database = await openPushSettings();
  try {
    return await new Promise((resolve, reject) => {
      const request = database.transaction(storeName).objectStore(storeName).get(labelKey);
      request.onsuccess = () => resolve(request.result ?? null);
      request.onerror = () => reject(request.error);
    });
  } finally {
    database.close();
  }
}

async function recordReadAccess(login, { keys, refused, at }) {
  const database = await openPushSettings();
  try {
    await new Promise((resolve, reject) => {
      const transaction = database.transaction(storeName, "readwrite");
      transaction.oncomplete = () => resolve();
      transaction.onabort = () => reject(transaction.error);
      const settings = transaction.objectStore(storeName);
      const owner = settings.get(labelKey);
      owner.onsuccess = () => {
        if (owner.result?.login !== login) return;
        for (const key of keys) {
          const id = ["read-access", login, ...key];
          const previous = settings.get(id);
          previous.onsuccess = () => {
            const last = previous.result;
            if (!last || at > last.at || (at === last.at && refused && !last.refused)) {
              settings.put({ refused, at }, id);
            }
          };
        }
      };
    });
  } finally {
    database.close();
  }
}

async function refusesRead(keys) {
  if (keys.length === 0) return false;
  const database = await openPushSettings();
  try {
    return await new Promise((resolve, reject) => {
      const transaction = database.transaction(storeName);
      let refused;
      transaction.oncomplete = () => resolve(refused);
      transaction.onabort = () => reject(transaction.error);
      const settings = transaction.objectStore(storeName);
      const owner = settings.get(labelKey);
      owner.onsuccess = () => {
        if (!owner.result) return;
        refused = false;
        for (const key of keys) {
          const access = settings.get(["read-access", owner.result.login, ...key]);
          access.onsuccess = () => {
            if (access.result?.refused) refused = true;
          };
        }
      };
    });
  } finally {
    database.close();
  }
}

globalThis.dispatchPushLabel = {
  read: readEnrollment,
  write: writeEnrollment,
  recordReadAccess,
  refusesRead,
};
