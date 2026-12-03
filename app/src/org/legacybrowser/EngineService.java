package org.legacybrowser;

import java.io.BufferedReader;
import java.io.File;
import java.io.FileOutputStream;
import java.io.InputStream;
import java.io.InputStreamReader;
import java.io.OutputStream;
import java.lang.reflect.Method;
import java.security.SecureRandom;
import java.util.LinkedList;
import java.util.Map;

import android.app.Service;
import android.content.Intent;
import android.content.SharedPreferences;
import android.content.pm.PackageInfo;
import android.os.Build;
import android.os.IBinder;

/** Extracts, starts and supervises the Go engine. */
public class EngineService extends Service {
    public static final String ACTION_RESTART = "org.legacybrowser.RESTART";

    /** Port and secret path token of the running engine (0 = not running). */
    public static volatile int port = 0;
    public static volatile String token = "";
    public static volatile String error = null;

    private volatile boolean stopped;
    private volatile Process proc;
    private Thread runner;

    public static boolean ready() {
        return port != 0;
    }

    /** Base URL of the engine, e.g. http://127.0.0.1:41234/abcd */
    public static String base() {
        return "http://127.0.0.1:" + port + "/" + token;
    }

    @Override
    public IBinder onBind(Intent intent) {
        return null;
    }

    @Override
    public int onStartCommand(Intent intent, int flags, int startId) {
        if (intent != null && ACTION_RESTART.equals(intent.getAction())) {
            error = null;
            Process p = proc;
            if (p != null) p.destroy();
        }
        synchronized (this) {
            if (runner == null || !runner.isAlive()) {
                runner = new Thread(new Runnable() {
                    public void run() {
                        loop();
                    }
                }, "engine");
                runner.start();
            }
        }
        return START_STICKY;
    }

    @Override
    public void onDestroy() {
        stopped = true;
        Process p = proc;
        if (p != null) p.destroy();
        super.onDestroy();
    }

    private void loop() {
        int quick = 0;
        while (!stopped) {
            long started = System.currentTimeMillis();
            try {
                run();
            } catch (Throwable t) {
                error = "Engine konnte nicht gestartet werden:\n" + t;
            }
            port = 0;
            if (stopped) break;
            quick = System.currentTimeMillis() - started < 15000 ? quick + 1 : 0;
            if (quick >= 4) return;
            sleep(2000);
        }
    }

    private void run() throws Exception {
        String abi = Build.CPU_ABI + " " + Build.CPU_ABI2;
        if (!abi.contains("armeabi-v7a") && !abi.contains("arm64")) {
            throw new IllegalStateException("CPU " + abi.trim() + " wird nicht unterstützt (ARMv7 nötig).");
        }
        File bin = new File(getFilesDir(), "engine");
        File ca = new File(getFilesDir(), "cacert.pem");
        extract("engine", bin);
        extract("cacert.pem", ca);
        bin.setExecutable(true, true);
        try {
            Runtime.getRuntime().exec(new String[] {"chmod", "700", bin.getAbsolutePath()}).waitFor();
        } catch (Exception ignored) {
        }
        byte[] rnd = new byte[16];
        new SecureRandom().nextBytes(rnd);
        StringBuilder tok = new StringBuilder();
        for (byte b : rnd) tok.append(Integer.toHexString((b & 0xff) | 0x100).substring(1));

        ProcessBuilder pb = new ProcessBuilder(bin.getAbsolutePath(), "-listen", "127.0.0.1:0", "-dns", dnsServers());
        Map<String, String> env = pb.environment();
        env.put("LEGACY_TOKEN", tok.toString());
        env.put("HOME", getFilesDir().getAbsolutePath());
        env.put("TMPDIR", getCacheDir().getAbsolutePath());
        env.put("SSL_CERT_FILE", ca.getAbsolutePath());
        pb.directory(getFilesDir());
        pb.redirectErrorStream(true);
        Process p = pb.start();
        proc = p;
        LinkedList<String> tail = new LinkedList<String>();
        OutputStream log = new FileOutputStream(new File(getFilesDir(), "engine.log"), false);
        long logged = 0;
        try {
            log.write(("Gerät: " + Build.MANUFACTURER + " " + Build.MODEL + ", Android " + Build.VERSION.RELEASE
                    + ", Kernel " + System.getProperty("os.version") + "\n").getBytes("UTF-8"));
            BufferedReader r = new BufferedReader(new InputStreamReader(p.getInputStream(), "UTF-8"));
            String line;
            while ((line = r.readLine()) != null) {
                if (line.startsWith("ENGINE_READY ")) {
                    token = tok.toString();
                    port = Integer.parseInt(line.substring(13).trim());
                    error = null;
                }
                tail.add(line);
                if (tail.size() > 30) tail.removeFirst();
                if (logged < 1000000) {
                    byte[] b = (line + "\n").getBytes("UTF-8");
                    log.write(b);
                    logged += b.length;
                }
            }
        } finally {
            log.close();
        }
        int code = p.waitFor();
        proc = null;
        port = 0;
        if (!stopped) {
            StringBuilder sb = new StringBuilder("Engine beendet (Code " + code + "), Kernel "
                    + System.getProperty("os.version") + "\n\n");
            for (String s : tail) sb.append(s).append('\n');
            error = sb.toString();
        }
    }

    private void extract(String asset, File target) throws Exception {
        PackageInfo pi = getPackageManager().getPackageInfo(getPackageName(), 0);
        String stamp = pi.versionCode + ":" + pi.lastUpdateTime;
        SharedPreferences prefs = getSharedPreferences("engine", MODE_PRIVATE);
        if (target.exists() && stamp.equals(prefs.getString("stamp_" + asset, ""))) return;
        File tmp = new File(target.getAbsolutePath() + ".tmp");
        InputStream in = getAssets().open(asset);
        OutputStream out = new FileOutputStream(tmp);
        try {
            byte[] buf = new byte[65536];
            int n;
            while ((n = in.read(buf)) > 0) out.write(buf, 0, n);
        } finally {
            in.close();
            out.close();
        }
        target.delete();
        if (!tmp.renameTo(target)) throw new IllegalStateException("Konnte " + asset + " nicht entpacken");
        prefs.edit().putString("stamp_" + asset, stamp).commit();
    }

    private static String dnsServers() {
        StringBuilder sb = new StringBuilder();
        try {
            Method get = Class.forName("android.os.SystemProperties").getMethod("get", String.class);
            for (String k : new String[] {"net.dns1", "net.dns2", "net.rmnet0.dns1", "net.wlan0.dns1", "dhcp.wlan0.dns1"}) {
                String v = (String) get.invoke(null, k);
                if (v != null && v.length() > 0 && v.indexOf(':') < 0 && sb.indexOf(v) < 0) {
                    if (sb.length() > 0) sb.append(',');
                    sb.append(v);
                }
            }
        } catch (Throwable ignored) {
        }
        return sb.toString();
    }

    static void sleep(long ms) {
        try {
            Thread.sleep(ms);
        } catch (InterruptedException ignored) {
        }
    }
}
