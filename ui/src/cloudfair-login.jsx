import React, { useCallback, useEffect, useState } from "react";
import { api } from "./api";

// Cloud Fair account login: pair this computer with the user's cloudfair.stream
// account. After approval in the browser, every Claude Code session in the
// environment sends its requests through the platform under that account.
export function CloudFairLogin({ running }) {
  const [state, setState] = useState(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const load = useCallback(async () => {
    try { setState(await api("/cloudfair")); } catch (e) { setError(e.message); }
  }, []);
  useEffect(() => { load(); }, [load, running]);
  useEffect(() => {
    if (!state?.pending) return;
    const timer = setInterval(load, 2000);
    return () => clearInterval(timer);
  }, [state?.pending, load]);
  const act = async (path) => {
    setBusy(true); setError("");
    try { await api(path, {}); await load(); } catch (e) { setError(e.message); } finally { setBusy(false); }
  };
  if (!state) return null;
  return <section className="cloudfair-login" aria-label="Cloud Fair 账号">
    <h3>Cloud Fair 账号</h3>
    {state.logged_in ? <>
      <p>已用 Cloud Fair 账号 <strong>{state.account || ""}</strong> 登录。环境里的 Claude Code 直接使用这个账号，不需要再登录 Claude；虚拟机的全部上网流量都走这个账号的 Cloud Fair 线路，线路不可用时虚拟机断网，不会改走本机网络。</p>
      {state.line_note && <p className="error-message">网络已关闭：{state.line_note}</p>}
      {!state.applied && <p className="footnote">{running ? "正在把登录信息写入环境…" : "环境启动后会自动生效。"}</p>}
      <button disabled={busy} onClick={() => act("/cloudfair/logout")}>退出登录</button>
    </> : state.pending ? <>
      <p>已在浏览器中打开 Cloud Fair。请核对网页上显示的配对码，并点击“允许”：</p>
      <p className="cloudfair-code">{state.pending.user_code}</p>
      <p className="footnote">浏览器没有打开？请访问 <a href={state.pending.verify_url} target="_blank" rel="noopener noreferrer">{state.pending.verify_url}</a></p>
      <button disabled={busy} onClick={() => act("/cloudfair/logout")}>取消</button>
    </> : <>
      <p>用 cloudfair.stream 的账号登录后，环境里的 Claude Code 可直接使用，用量按网站账号计费，不需要登录 Claude；虚拟机的上网流量也会走这个账号的 Cloud Fair 线路。</p>
      <button className="primary" disabled={busy} onClick={() => act("/cloudfair/login")}>用 Cloud Fair 账号登录</button>
    </>}
    {(error || state.error) && <p className="error-message">{error || state.error}</p>}
  </section>;
}
