// Minimal browser client for the hot storage API, authenticated with the
// user's JWT.
class Openfort {
  constructor(accessToken, hotStorageURL = "http://localhost:7054") {
    this._accessToken = accessToken;
    this._hotStorageURL = hotStorageURL;
  }

  async _request(method, endpoint, data) {
    const options = {
      method,
      headers: { Authorization: `Bearer ${this._accessToken}` },
    };
    if (data !== undefined) {
      options.headers["Content-Type"] = "application/json";
      options.body = JSON.stringify(data);
    }

    const response = await fetch(`${this._hotStorageURL}${endpoint}`, options);
    if (!response.ok) {
      throw new Error(`Request failed: ${response.status} - ${await response.text()}`);
    }
    return response.json();
  }

  init(chainId) {
    return this._request("POST", "/v1/devices/init", { chainId });
  }

  register(chainId, address, share) {
    return this._request("POST", "/v1/devices/register", { chainId, address, share });
  }

  listDevices() {
    return this._request("GET", "/v1/devices");
  }

  getPrimaryDevice() {
    return this._request("GET", "/v1/devices/primary");
  }

  listAccounts() {
    return this._request("GET", "/v2/accounts");
  }

  importShare(shareData) {
    return this._request("POST", "/v2/accounts/import-share", shareData);
  }
}

// Make it globally available
window.Openfort = Openfort;
