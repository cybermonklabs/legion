const storeName = "settings";
const labelKey = "device-label";

// The worker can renew a subscription without an open page or access to its localStorage.
function openPushSettings() {
  return new Promise((resolve, reject) => {
    const request = indexedDB.open("dispatch-push", 1);
    request.onupgradeneeded = () => request.result.createObjectStore(storeName);
    request.onsuccess = () => resolve(request.result);
    request.onerror = () => reject(request.error);
  });
}

async function writeDeviceLabel(label) {
  const database = await openPushSettings();
  try {
    await new Promise((resolve, reject) => {
      const transaction = database.transaction(storeName, "readwrite");
      transaction.oncomplete = () => resolve();
      transaction.onabort = () => reject(transaction.error);
      transaction.objectStore(storeName).put(label, labelKey);
    });
  } finally {
    database.close();
  }
}

async function readDeviceLabel() {
  const database = await openPushSettings();
  try {
    return await new Promise((resolve, reject) => {
      const request = database.transaction(storeName).objectStore(storeName).get(labelKey);
      request.onsuccess = () => resolve(request.result ?? "");
      request.onerror = () => reject(request.error);
    });
  } finally {
    database.close();
  }
}

globalThis.dispatchPushLabel = { read: readDeviceLabel, write: writeDeviceLabel };
